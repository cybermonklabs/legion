#!/usr/bin/env bash
# Tests for database_cost.py, the reader of what the Go tests' databases cost in one CI run: the
# rows M5 of the db-cost plan of #7215 (its S4 and its Trace table), and, as its last row,
# C5d, the harness of list_corpus_census.py (list_corpus_census.test.sh), which this step runs too.
#
# The reader reads GitHub only through gh. Here gh is a stand-in on PATH that answers collect's
# reads from a directory: `gh api repos/cybermonklabs/legion/actions/runs/<id>/attempts/<n>` (its
# run.json), `.../attempts/<n>/jobs?per_page=100&page=<p>` (its jobs-page-<p>.json), `gh api
# --allow-escape-sequences .../actions/jobs/<id>/logs` (its job-<id>.log; without the flag the
# refusal gh 2.98.0 prints), `gh api --include rate_limit` (a header block whose
# x-ratelimit-reset is two seconds ahead) and `gh run download <run> -R cybermonklabs/legion -n
# <name> -D <dir>` (a copy of its <name>/, or gh's `no artifact matches any of the names or
# patterns provided`). Its first answer is a rate-limit refusal when GH_RATE_LIMIT_ONCE names a
# file not yet there. Every other call is refused with exit 1. Nothing here reaches the network.
#
# The fixtures are those of testdata/database-cost/, whose README says how each was captured. The
# cases read them through directories put together here in collect's layout (run.json,
# jobs-page-<p>.json, go-test-events-<job id>/, bun-test-reports-<job id>/, job-<job id>.log):
#
#   the coherent run   the jobs of run 47304795518 below, its run.json, and a jobs page cut to
#                      them, holding: text-checks' and dispatch-memory's own artifacts, with an
#                      `open` span line written here for each execution of a deps-rule package
#                      (those jobs ran before the recorder, and run no wrapper, so a line of that
#                      package inside the execution is its file); the skip counter's job made of
#                      its own route-adopter events and row, the pod's backend-count capture
#                      (pod-b4/backend-count) and the pod's skip counter run (pod-b8, its
#                      controls, its rows, and its stdout as the job's log, after the restore
#                      step's group of the job's own log, its cache restore); the pi-legion job's
#                      bun report and the pod's label-texts runs (pod-b6) as its artifact; and
#                      each capture of pod-b4 as the artifact of one job: api-pause-cont as
#                      envoy-go-race-api leg 3, delivery-history as its leg 1, legionfacts as
#                      envoy-go leg 5, cipher-store as leg 2, cipher-storetest-own-servers as
#                      leg 3, storetest-past-end as leg 4, store as envoy-go-race leg 5,
#                      store-census as its leg 6, daemon-store as daemon-go leg 2 and
#                      launcher-testpg as its leg 1. A job whose artifact is a pod capture keeps
#                      its times and, on the page, only the runner's own `Set up job` and
#                      `Complete job` steps, which time its work, and its cache restore step,
#                      since the capture made none of the files its workflow's steps name; the
#                      rest keep theirs. Each job the run measures but text-checks (no restore
#                      step) and the skip counter (above) has as its log its own cache restore
#                      step's group (run-47304795518/restore-<id>.txt). users.txt is the
#                      packages these hold, each with the rule database-users.sh --rule gives
#                      it. testdata/database-cost/golden/database-cost.md retains M5a's historical
#                      report, not a regenerated expectation for the current reader. Its original
#                      inputs are the coherent run and users file this harness constructs below
#                      as $work/coherent and $work/users-coherent.txt.
#                      Its reader tree uses run-47304795518/tree.tar.gz with the instrumented
#                      plans_test.go from plans_test.seed-spans.go.txt overlaid
#                      for these pod captures alone (the fixture README records its source).
#   the historical run the directory run-47304795518/ itself, whose artifacts predate the
#                      recorder and the reader: its leg 5 holds legionfacts's events (M5n, M5c),
#                      its skip counter's historical artifact (M5p, M5ae) and its log (M5bl), its
#                      race-impossible (M5w, and with its steps M5av) and daemon-go leg 2 (M5aa)
#                      artifacts, each read as a run of that one job; M5z takes text-checks' file,
#                      and M5au envoy-go-race-api leg 3's whole artifact, out of the coherent run.
#   B14's exact hit    b14-exact/: the jobs page entry, run.json and restore step's log of job
#                      147136319002 (docs / build) of pull-request run 47964434462, with its tree's
#                      two workflows (M5bl). B14's fallback is the skip counter's log above, and its
#                      job with no restore step the coherent run's text-checks. Its miss, its miss
#                      under fail-on-cache-miss and its log with no restore line or no restore
#                      group are made here from that log by tools.py restore-variant, from the text
#                      of actions/cache's src/restoreImpl.ts at 55cc8345: no CI run printed them.
#   the measured run   run-47502597145/attempts.tar.gz, unpacked here: attempt 2 of the measured
#                      head's run, collected and cut to the jobs of S6's table, read with attempt
#                      1's jobs pages as its second attempt and with run-47502597145/users.txt
#                      and dispositions.tsv (M5ak); its golden,
#                      testdata/database-cost/golden/database-cost-m5ak.md, is the section of the
#                      suites of report's output over it:
#                        .github/scripts/database_cost.py report --into <attempt-2> --users
#                          run-47502597145/users.txt --run 47502597145 --repo <unpacked tree.tar.gz>
#                          --second <attempt-1> --dispositions run-47502597145/dispositions.tsv
#                          --detail $work/m5ak-detail.txt
#                      cut by tools.py section from its "## Suites over 8 minutes and each cost on
#                      them" line to the next "## " line.
#   the scratch boot   c6a/database-cost/none-44491.jsonl, the span file of C6a's test run outside
#                      the wrapper, with go test events written here around its lines as one
#                      daemon-go job's (M5am).
#   the stock          c3a/database-cost/none-12954.jsonl, the span file of C3a's test run outside
#                      the wrapper, written into a run the same way (M5al).
#   synthetic runs     jobs, events, rows and span lines written here by tools.py from a spec,
#                      for the rules no capture holds whole: M5e's lifetimes and shared
#                      checkpoints, M5i's nested spans, M5ac's 200 ms OpenFrom callback (the
#                      capture of M3a's own is not among the fixtures), M5j's and M5o's suites
#                      (M5j's second attempts are jobs pages alone), M5k's cuts, and M5an's
#                      server logs, M5ao's job service readings, M5ap's WAL trials and M5aq's
#                      create strategies, which no capture holds since the readers took no WAL
#                      position before them; M5ar's span file of 200 MiB, padded here and
#                      removed after its row, M5as's cuts over three shared attempt directories,
#                      which counted.py reads through the reader's own main with its reads
#                      counted, and M5at's failed and cancelled jobs, from M5j's and M5l's runs;
#                      M5aw's executions that ran no binary, M5ax's lost and new subtests,
#                      whole-suite evidence coverage and M5bm's re-runs and workloads.
#                      Each synthetic job has timed steps and skipped cache restores.
#                      Synthetic read windows and ordered statements are constructed here, never
#                      added to a retained capture. Historical missing windows remain gaps.
#   the main tips      main-tip/checkout-600918f7.txt, the checkout step cut from the skip
#                      counter's log of run 47502597145 attempt 2 (its head merged into main tip
#                      600918f7...), and main-tip/checkout-other-tip.txt, the same step made to
#                      merge that head into another tip: each is the log of a `changes` job that
#                      tools.py changes adds to a run, in the runs of the cuts (M5j, M5k, M5as)
#                      and of kept (M5l), and the log collect reads of the changes job (M5t).
#
# M5u is label-texts.test.ts's own test ("build with RUNNER_TEMP set and no LABEL_TEXTS_EVENTS
# ..."), which the pi-legion job's bun run holds; it is not run here.
#
# Everything is written under $TMPDIR (mktemp -d honours it).
#
# Run from anywhere: .github/scripts/database_cost.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(cd "$script_dir/../.." && pwd)
reader="$script_dir/database_cost.py"
fixtures="$script_dir/testdata/database-cost"
historical="$fixtures/run-47304795518"
run=47304795518

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# lacks <text> <regex>: true/false for check; true when no line of the text matches.
lacks() { grep -q -- "$2" <<<"$1" && echo false || echo true; }

cat >"$work/tools.py" <<'EOF'
"""The harness's own reading and writing of fixtures: what bash and jq would spell at length."""
import calendar
import importlib.util
import json
import os
import re
import shutil
import sys
from pathlib import Path

TIME = re.compile(r"(\d{4})-(\d\d)-(\d\d)T(\d\d):(\d\d):(\d\d)(\.\d+)?Z$")


def epoch(text):
    found = TIME.match(text)
    parts = [int(found.group(i)) for i in range(1, 7)]
    return calendar.timegm(tuple(parts)) + (float("0" + found.group(7)) if found.group(7) else 0.0)


def iso(seconds):
    whole = int(seconds)
    rest = seconds - whole
    return __import__("time").strftime("%Y-%m-%dT%H:%M:%S", __import__("time").gmtime(whole)) + f"{rest:.9f}"[1:] + "Z"


def stamp(seconds):
    """A time as a jobs page gives it: whole seconds, or, for a time between two, its fraction too
    (iso's nine digits), so a fixture can time a job a fraction of a second past a bound."""
    return iso(seconds)[:19] + "Z" if seconds == int(seconds) else iso(seconds)


READER = {}


def reader_tree(root):
    """database_cost.py (DATABASE_COST_READER), loaded once without writing bytecode, and its Repo of
    the tree at root, each read once."""
    if "module" not in READER:
        path = Path(os.environ["DATABASE_COST_READER"])
        sys.dont_write_bytecode = True
        sys.path.insert(0, str(path.parent))
        spec = importlib.util.spec_from_file_location("database_cost_fixture_reader", path)
        module = importlib.util.module_from_spec(spec)
        sys.modules[spec.name] = module
        spec.loader.exec_module(module)
        READER["module"] = module
    module = READER["module"]
    trees = READER.setdefault("trees", {})
    if root not in trees:
        trees[root] = module.Repo(root)
    return module, trees[root]


def skipped_restores(root, name):
    """The jobs page's step of each cache restore step the reader finds in the job's workflow plan at
    root (its restore_steps, by the workflow step the page names), shown skipped, as a page shows a
    step whose if did not hold: a synthetic job ran no cache restore, and its page proves it."""
    module, tree = reader_tree(root)
    steps, shown = [], []
    for entry in module.restore_steps(tree, module.JobPlan(tree, name)) or []:
        api = entry["api"]
        if any(api is other for other in shown):
            continue
        shown.append(api)
        steps.append({"name": str(api.get("name") or f"Run {api.get('uses')}"), "status": "completed",
                      "conclusion": "skipped"})
    return steps


def events(path):
    return [json.loads(line) for line in Path(path).read_text().split("\n") if line.strip()]


def write_events(path, items):
    Path(path).write_text("".join(json.dumps(item) + "\n" for item in items))


def span_files(directory):
    return sorted(Path(directory).rglob("database-cost/*.jsonl"))


def tables(doc):
    out, title, lines, i = {}, None, Path(doc).read_text().split("\n"), 0
    while i < len(lines):
        if lines[i].startswith("### "):
            title = lines[i][4:]
        elif lines[i].startswith("| ") and title and i + 1 < len(lines) and lines[i + 1].startswith("| ---"):
            columns = [c.strip() for c in lines[i].strip().strip("|").split(" | ")]
            rows = []
            i += 2
            while i < len(lines) and lines[i].startswith("|"):
                rows.append((i, [c.strip() for c in re.split(r"(?<!\\)\|", lines[i].strip())[1:-1]]))
                i += 1
            out[title] = (columns, rows)
            title = None
            continue
        i += 1
    return out, lines


def find_row(doc, title, keys):
    found, lines = tables(doc)
    columns, rows = found[title]
    for index, row in rows:
        if row[:len(keys)] == keys:
            return columns, index, row, lines
    raise SystemExit(f"no row {keys} in {title}")


def page(args):
    """page <into> <fixture run dir> <id>[:nosteps]...: a jobs page of those jobs. A :nosteps job
    keeps, with their captured times and conclusions, only the two steps the runner itself names on
    every jobs page, `Set up job` and `Complete job`, and its actions/cache steps (`Run
    actions/cache...`), whose outcome its log holds: no step of its workflow that writes or reads go
    test events shows as run, its work, from the first step's start to the last step's end, is still
    the run's, and its cache restore still shows as run."""
    into, source, specs = Path(args[0]), Path(args[1]), args[2:]
    jobs = {}
    for path in sorted(source.glob("jobs-page-*.json")):
        for job in json.loads(path.read_text())["jobs"]:
            jobs[str(job["id"])] = job
    out = []
    for spec in specs:
        job_id, _, how = spec.partition(":")
        job = dict(jobs[job_id])
        if how == "nosteps":
            job["steps"] = [step for step in job.get("steps") or [] if step.get("name") in ("Set up job", "Complete job")
                            or str(step.get("name") or "").startswith("Run actions/cache")]
        out.append(job)
    into.mkdir(parents=True, exist_ok=True)
    (into / "jobs-page-1.json").write_text(json.dumps({"total_count": len(out), "jobs": out}))


def open_line(args):
    """open <artifact> <events file> <package> <pid>: an open span line of a binary of the
    package's execution in that file, as testdbcost writes it outside the wrapper."""
    artifact, name, package, pid = Path(args[0]), args[1], args[2], int(args[3])
    start = next(epoch(e["Time"]) for e in events(artifact / name)
                 if e.get("Package") == package and e.get("Action") == "start" and not e.get("Test"))
    line = {"v": 1, "package": package, "pid": pid, "ppid": 1, "exec_row": "none", "test": "", "kind": "open",
            "key": "init", "start": round(start + 0.01, 6), "seconds": 0, "error": False}
    (artifact / "database-cost").mkdir(exist_ok=True)
    with open(artifact / "database-cost" / f"none-{pid}.jsonl", "a") as f:
        f.write(json.dumps(line, separators=(",", ":")) + "\n")


def drop_terminal(args):
    path, package = args
    items = events(path)
    index = max(i for i, e in enumerate(items) if e.get("Package") == package and not e.get("Test")
                and e.get("Action") in ("pass", "fail", "skip"))
    del items[index]
    write_events(path, items)


def drop_package(args):
    path, package = args
    write_events(path, [e for e in events(path) if e.get("Package") != package])


def drop_test(args):
    """drop-test <events file> <test>: remove every event of the test and of its subtests."""
    path, test = args
    write_events(path, [e for e in events(path) if not (e.get("Test") == test or str(e.get("Test", "")).startswith(test + "/"))])


def set_result(args):
    """set-result <events file> <test> <action>: the test's final event becomes that action."""
    path, test, action = args
    items = events(path)
    for e in items:
        if e.get("Test") == test and e.get("Action") in ("pass", "fail", "skip"):
            e["Action"] = action
    write_events(path, items)


def add_test(args):
    """add-test <events file> <package> <test>: a run and a pass of the test, before the
    package's terminal event."""
    path, package, test = args
    items = events(path)
    index = max(i for i, e in enumerate(items) if e.get("Package") == package and not e.get("Test")
                and e.get("Action") in ("pass", "fail", "skip"))
    moment = items[index]["Time"]
    items[index:index] = [{"Time": moment, "Action": "run", "Package": package, "Test": test},
                          {"Time": moment, "Action": "pass", "Package": package, "Test": test, "Elapsed": 0.01}]
    write_events(path, items)


def truncate(args):
    path = Path(args[0])
    data = path.read_bytes().rstrip(b"\n")
    cut = data.rfind(b"\n")
    path.write_bytes(data[:cut + 1 + (len(data) - cut) // 2])


def rm_spans(args):
    """rm-spans <dir> <kind> <test>: remove every span line of that kind and top-level test."""
    directory, kind, test = args
    for path in span_files(directory):
        kept = [line for line in path.read_text().split("\n") if line.strip()
                and not (json.loads(line)["kind"] == kind and json.loads(line)["test"].split("/")[0] == test)]
        path.write_text("".join(line + "\n" for line in kept))


def add_span(args):
    """add-span <span file> <json fields>: a line like the file's own open line, with those fields."""
    path, fields = Path(args[0]), json.loads(args[1])
    base = json.loads(next(line for line in path.read_text().split("\n") if line.strip()))
    base.update(fields)
    with open(path, "a") as f:
        f.write(json.dumps(base, separators=(",", ":")) + "\n")


def span_sum(args):
    """span-sum <dir> <kind> <key or -> <test or ->: the summed seconds of those span lines."""
    directory, kind, key, test = args
    total = 0.0
    for path in span_files(directory):
        for line in path.read_text().split("\n"):
            if not line.strip():
                continue
            span = json.loads(line)
            if span["kind"] == kind and key in ("-", span["key"]) and test in ("-", span["test"].split("/")[0]):
                total += span["seconds"]
    print(f"{total:.2f}")


def union_migrations(args):
    """union-migrations <dir> [<db>]: the length of the union of the migrate spans' intervals
    of each process, of one database or all: each migration second once."""
    directory = args[0]
    db = args[1] if len(args) > 1 else None
    by_pid = {}
    for path in span_files(directory):
        for line in path.read_text().split("\n"):
            if not line.strip():
                continue
            span = json.loads(line)
            if span["kind"] != "migrate" or (db and span.get("attrs", {}).get("db") != db):
                continue
            by_pid.setdefault(span["pid"], []).append((span["start"], span["start"] + span["seconds"]))
    total = 0.0
    for intervals in by_pid.values():
        end = None
        for a, b in sorted(intervals):
            if end is None or a > end:
                total += b - a
                end = b
            elif b > end:
                total += b - end
                end = b
    print(f"{total:.2f}")


def seed_gap(args):
    """seed-gap <dir> <test>: from the end of the create of the test's database to the start of
    its first migration (a store run or a helper's migrate span on it)."""
    directory, test = args
    spans = [json.loads(line) for path in span_files(directory) for line in path.read_text().split("\n") if line.strip()]
    total = 0.0
    for span in spans:
        attrs = span.get("attrs", {})
        if span["kind"] == "create" and attrs.get("database") == "test" and span["test"].split("/")[0] == test:
            starts = [s["start"] for s in spans if s["kind"] == "migrate" and s.get("attrs", {}).get("db") == attrs["db"]]
            if starts:
                total += max(0.0, min(starts) - (span["start"] + span["seconds"]))
    print(f"{total:.2f}")


def cell(args):
    """cell <doc> <title> <column> <key>...: one cell of a table."""
    doc, title, column, keys = args[0], args[1], args[2], args[3:]
    columns, _, row, _ = find_row(doc, title, keys)
    print(row[columns.index(column)])


def set_cell(args):
    doc, title, column, value, keys = args[0], args[1], args[2], args[3], args[4:]
    columns, index, row, lines = find_row(doc, title, keys)
    row[columns.index(column)] = value
    lines[index] = "| " + " | ".join(row) + " |"
    Path(doc).write_text("\n".join(lines))


def swap(args):
    doc, title, a, b = args[0], args[1], int(args[2]), int(args[3])
    found, lines = tables(doc)
    rows = found[title][1]
    (ia, _), (ib, _) = rows[a], rows[b]
    lines[ia], lines[ib] = lines[ib], lines[ia]
    Path(doc).write_text("\n".join(lines))


def keys(args):
    doc, title, width = args[0], args[1], int(args[2])
    found, _ = tables(doc)
    for _, row in found[title][1]:
        print(" / ".join(row[:width]))


def seed_tests(args):
    """seed-tests <plans_test.go>: each Test function whose body calls seedExec."""
    text = Path(args[0]).read_text()
    for found in re.finditer(r"^func (Test\w+)\(.*?\n}\n", text, re.M | re.S):
        if "seedExec(" in found.group(0):
            print(found.group(1))


def module_path(repo, package_dir):
    module_dir = package_dir
    while not (Path(repo) / module_dir / "go.mod").is_file():
        module_dir = module_dir.rsplit("/", 1)[0]
    module = re.search(r"^module\s+(\S+)", (Path(repo) / module_dir / "go.mod").read_text(), re.M).group(1)
    return module + package_dir[len(module_dir):]


def timed_steps(start, end, restores=()):
    """A job's steps on its jobs page: `Set up job` from start to the middle, a step its if skipped,
    which the page gives no times, the restores given (skipped_restores), and `Complete job` from the
    middle to end, each numbered in that order. The job's work runs from start to end, as
    database_cost.py's Job.work reads it from the first step's start to the last step's end of the
    steps that were not skipped: a control that takes one step's time away leaves the other's, which
    the reader must not read as the job's work."""
    middle = start + (end - start) / 2
    steps = [{"name": "Set up job", "status": "completed", "conclusion": "success",
              "started_at": stamp(start), "completed_at": stamp(middle)},
             {"name": "Run a step its if skipped", "status": "completed", "conclusion": "skipped"},
             *restores,
             {"name": "Complete job", "status": "completed", "conclusion": "success",
              "started_at": stamp(middle), "completed_at": stamp(end)}]
    return [dict(step, number=number) for number, step in enumerate(steps, 1)]


def synth(args):
    """synth <into> <spec.json> <repo>: a collected run of the spec's jobs, each binary's events,
    row and span file written as go test, go-cpu-exec.py and testdbcost write them; the spec's
    attempt (default 1) and head (default forty zeros) are the run's and each job's. A binary's
    reading is [num_done, num_requested, write ms, sync ms], and a fifth item, an object, sets more
    of its fields (wal_insert_lsn, instance_id). A job's service, {"before": ..., "after": ...},
    is written as pg-service-readings.py writes pg-service/<phase>.json: each phase a list of
    pg-counters lines (each line's vars, server and read_s filled in where it gives none), or a
    string, the reason the whole reading was not taken; a phase the spec does not name has no file.
    Each job has the steps timed_steps gives on its jobs page, from its start for its seconds, as its
    work (database_cost.py's Job.work), with each cache restore step of its workflow plan at <repo>
    shown skipped (skipped_restores); a job's `wait` and `linger` put its own started_at that many
    seconds before its first step and its completed_at that many after its last, as the jobs page
    gives a job's wait for a runner and its delay after its last step. A job's seconds may hold a
    fraction, which its times then hold too (stamp)."""
    into, spec, repo = Path(args[0]), json.loads(Path(args[1]).read_text()), args[2]
    into.mkdir(parents=True, exist_ok=True)
    attempt, head = spec.get("attempt", 1), spec.get("head", "0" * 40)
    (into / "run.json").write_text(json.dumps({"id": spec["run"], "event": spec.get("event", "pull_request"),
                                               "head_sha": head, "run_attempt": attempt}))
    jobs = []
    for job in spec["jobs"]:
        start = epoch(job["start"])
        end = start + job["seconds"]
        jobs.append({"id": job["id"], "run_id": spec["run"], "run_attempt": attempt, "name": job["name"],
                     "head_sha": head, "status": "completed", "conclusion": "success",
                     "started_at": stamp(start - job.get("wait", 0)), "completed_at": stamp(end + job.get("linger", 0)),
                     "steps": timed_steps(start, end, skipped_restores(repo, job["name"]))})
        if not job.get("binaries"):
            continue
        artifact = into / f"go-test-events-{job['id']}"
        (artifact / "cpu").mkdir(parents=True, exist_ok=True)
        (artifact / "database-cost").mkdir(exist_ok=True)
        for number, binary in enumerate(job["binaries"], 1):
            # Each binary is a go test run of its own, with its own event file: two runs of one
            # package at once are two go commands.
            stream = []
            # Source-constructed database work needs an explicit constructed server as well.
            # No retained capture is changed by this default.
            if "server" not in binary and binary.get("spans"):
                binary = dict(binary, server="eeeeeeeeeeee", readings=[[0, 0, 0, 0], [0, 0, 0, 0]])
            package = module_path(repo, binary["package"])
            a = start + binary["at"]
            b = a + binary["wall"]
            pid = 50000 + 10 * number + job["id"] % 7
            row_id = f"{int(a * 1e9)}-{pid - 1}"
            stream.append({"Time": iso(a - 0.03), "Action": "start", "Package": package})
            for test in binary.get("tests", []):
                t0 = a + test.get("at", 0.0)
                stream.append({"Time": iso(t0), "Action": "run", "Package": package, "Test": test["name"]})
                if test.get("paused"):
                    stream.append({"Time": iso(t0), "Action": "pause", "Package": package, "Test": test["name"]})
                    stream.append({"Time": iso(t0 + 0.001), "Action": "cont", "Package": package, "Test": test["name"]})
                stream.append({"Time": iso(t0 + test["elapsed"]), "Action": test.get("result", "pass"), "Package": package,
                               "Test": test["name"], "Elapsed": test["elapsed"]})
            stream.append({"Time": iso(b + 0.002), "Action": "pass", "Package": package, "Elapsed": round(b - a + 0.032, 3)})
            postgres = []
            if binary.get("server"):
                before, after = binary["readings"]
                reading = lambda r, moment: {"server_version_num": 180007,
                                     "server_version": "18.7 (Debian 18.7-1.pgdg13+5)", "system_identifier": "7700000000000000001",
                                     "instance_id": binary["server"], "source": "pg_stat_checkpointer",
                                     "num_timed": 0, "num_requested": r[1], "num_done": r[0], "write_time": r[2],
                                     "sync_time": r[3], "buffers_written": 0, "stats_reset": "",
                                     "read_start": moment, "read_end": moment + 0.001,
                                     **(r[4] if len(r) > 4 else {})}
                postgres = [{"var": "DISPATCH_TEST_DATABASE_URL", "vars": ["DISPATCH_TEST_DATABASE_URL"],
                             "server": "7700000000000000001", "instance_id": binary["server"],
                             "server_version_num": 180007, "source": "pg_stat_checkpointer",
                             "before": reading(before, a - 0.01), "after": reading(after, b + 0.01), "read_s": 0.01}]
            row = {"v": 1, "id": row_id, "parent": None, "go_pid": pid - 2, "pid": pid, "job": None, "step": None,
                   "cwd": binary["package"], "binary": binary["package"].rsplit("/", 1)[1] + ".test",
                   "args": ["-test.paniconexit0", "-test.v=test2json"], "start": round(a, 6), "wall_s": binary["wall"],
                   "user_s": 1.0, "sys_s": 0.5, "self_user_s": 1.0, "self_sys_s": 0.5, "children_user_s": 0.0,
                   "children_sys_s": 0.0, "maxrss_kib": 1000, "exit": 0, "signal": None, "postgres": postgres}
            (artifact / "cpu" / f"{row_id}.json").write_text(json.dumps(row))
            lines = [{"kind": "open", "key": "init", "test": "", "at": 0.001, "seconds": 0}] + binary.get("spans", [])
            with open(artifact / "database-cost" / f"{row_id}-{pid}.jsonl", "w") as f:
                for span in lines:
                    line = {"v": 1, "package": package, "pid": pid, "ppid": pid - 1, "exec_row": row_id,
                            "test": span.get("test", ""), "kind": span["kind"], "key": span.get("key", "synth"),
                            "start": round(a + span["at"], 6), "seconds": span["seconds"], "error": span.get("error", False)}
                    attrs = dict(span.get("attrs") or {})
                    if span["kind"] in ("create", "drop") and "statements" not in attrs and "statement" not in attrs and not span.get("error"):
                        attrs["statement"] = "not run" if attrs.get("reused") else "ran"
                        attrs["statements"] = [] if attrs.get("reused") else [
                            {"stmt_start": line["start"], "stmt_seconds": line["seconds"],
                             "created" if span["kind"] == "create" else "dropped": True}]
                    for entry in attrs.get("statements", []):
                        if "at" in entry:
                            entry["stmt_start"] = a + entry.pop("at")
                    if attrs:
                        line["attrs"] = attrs
                    f.write(json.dumps(line, separators=(",", ":")) + "\n")
            stream.sort(key=lambda e: epoch(e["Time"]))
            write_events(artifact / f"synth-{number}.jsonl", stream)
        for phase, lines in job.get("service", {}).items():
            record = {"v": 1, "phase": phase, "job": None, "time": round(start, 6), "names": ["DISPATCH_TEST_DATABASE_URL"],
                      "unread": lines if isinstance(lines, str) else None, "seconds": 0.01,
                      "lines": [] if isinstance(lines, str) else
                      [{"vars": [line["var"]], "server": "7700000000000000001", "read_s": 0.01,
                        "stats_reset": "", **line} for line in lines]}
            (artifact / "pg-service").mkdir(exist_ok=True)
            (artifact / "pg-service" / f"{phase}.json").write_text(json.dumps(record))
    (into / "jobs-page-1.json").write_text(json.dumps({"total_count": len(jobs), "jobs": jobs}))


def col(args):
    """col <doc> <title> <column> [<match column> <value>]: the column of each row, or of each
    row whose match column holds the value."""
    doc, title, column = args[0], args[1], args[2]
    found, _ = tables(doc)
    columns, rows = found[title]
    for _, row in rows:
        if len(args) > 3 and row[columns.index(args[3])] != args[4]:
            continue
        print(row[columns.index(column)])


def store_run_inside(args):
    """store-run-inside <span file> <kind>: a store run in the middle half of the first span of
    that kind, on its database; prints its seconds."""
    path, kind = Path(args[0]), args[1]
    spans = [json.loads(line) for line in path.read_text().split("\n") if line.strip()]
    outer = next(span for span in spans if span["kind"] == kind)
    seconds = round(outer["seconds"] / 2, 6)
    line = dict(outer, kind="migrate", key="store", test="", start=round(outer["start"] + outer["seconds"] / 4, 6),
                seconds=seconds, attrs={"source": "store", "db": outer["attrs"]["db"], "version": 999, "name": "planted"})
    with open(path, "a") as f:
        f.write(json.dumps(line, separators=(",", ":")) + "\n")
    print(f"{seconds:.2f}")


def add_reading(args):
    """add-reading <span file> <test> <phase> <pg-counters line file>: a server_reading line of
    the server that pg-counters line read, as testdbcost.ServerReading writes it."""
    path, test, phase, source = Path(args[0]), args[1], args[2], Path(args[3])
    counters = json.loads(source.read_text())
    reading = {name: counters[name] for name in ("server_version_num", "system_identifier", "instance_id", "source",
                                                 "num_timed", "num_requested", "num_done", "write_time", "sync_time",
                                                 "buffers_written", "stats_reset")}
    spans = [json.loads(line) for line in path.read_text().split("\n") if line.strip()]
    first = next(span for span in spans if span["test"] == test)
    line = dict(spans[0], test=test, kind="server_reading", key="own_server", seconds=0, error=False,
                start=round(first["start"] + (-0.001 if phase == "before" else first["seconds"] + 0.001), 6),
                attrs={"server": "own:" + counters["instance_id"], "phase": phase, "reading": reading})
    with open(path, "a") as f:
        f.write(json.dumps(line, separators=(",", ":")) + "\n")


def rows_from(args):
    """rows-from <cpu dir> <unix seconds>: the id of each row that starts then or later."""
    for path in sorted(Path(args[0]).glob("*.json")):
        row = json.loads(path.read_text())
        if row["start"] >= float(args[1]):
            print(row["id"])


def row_with(args):
    """row-with <cpu dir> <text> <cwd end>: the id of each row of a package whose cwd ends so,
    one of whose args holds the text."""
    for path in sorted(Path(args[0]).glob("*.json")):
        row = json.loads(path.read_text())
        if row["cwd"].endswith(args[2]) and any(args[1] in arg for arg in row["args"]):
            print(row["id"])


def margins(args):
    """margins <events file> <package> <row file>: how long before the row the execution's start
    event comes, and how long after the row's end its terminal event, in milliseconds."""
    items = [e for e in events(args[0]) if e.get("Package") == args[1] and not e.get("Test")]
    start = next(epoch(e["Time"]) for e in items if e["Action"] == "start")
    end = next(epoch(e["Time"]) for e in items if e["Action"] in ("pass", "fail", "skip"))
    row = json.loads(Path(args[2]).read_text())
    print(f"{(row['start'] - start) * 1000:.1f} {(end - row['start'] - row['wall_s']) * 1000:.1f}")


def reading_delta(args):
    """reading-delta <span file> <server>: num_requested after less before, of that server's readings."""
    readings = {}
    for line in Path(args[0]).read_text().split("\n"):
        if line.strip():
            span = json.loads(line)
            if span["kind"] == "server_reading" and span["attrs"]["server"] == args[1]:
                readings[span["attrs"]["phase"]] = span["attrs"]["reading"]["num_requested"]
    print(readings["after"] - readings["before"])


def span_run(args):
    """span-run <into> <span file> <job seconds>: a collected run of one daemon-go job that ran the
    test of a span file outside the wrapper (Appendix B items 10 and 11): the file as its
    database-cost/ holds it, and the go test events of its package written around the file's
    lines, each test and subtest from just before its first span to just after its last; its jobs
    page shows the cache restore steps of its workflow plan at DATABASE_COST_REPO skipped."""
    into, source, seconds = Path(args[0]), Path(args[1]), float(args[2])
    spans = [json.loads(line) for line in source.read_text().split("\n") if line.strip()]
    package = spans[0]["package"]
    windows = {}
    for span in spans:
        names = [span["test"].split("/")[0], span["test"]] if span["test"] else []
        for name in dict.fromkeys(names):
            a, b = windows.get(name, (span["start"], span["start"] + span["seconds"]))
            windows[name] = (min(a, span["start"]), max(b, span["start"] + span["seconds"]))
    first = min(span["start"] for span in spans)
    last = max(span["start"] + span["seconds"] for span in spans)
    stream = [{"Time": iso(first - 0.05), "Action": "start", "Package": package}]
    for name, (a, b) in windows.items():
        pad = 0.02 if "/" not in name else 0.01
        stream.append({"Time": iso(a - pad), "Action": "run", "Package": package, "Test": name})
        stream.append({"Time": iso(b + pad), "Action": "pass", "Package": package, "Test": name,
                       "Elapsed": round(b - a + 2 * pad, 3)})
    stream.append({"Time": iso(last + 0.05), "Action": "pass", "Package": package, "Elapsed": round(last - first + 0.1, 3)})
    stream.sort(key=lambda e: epoch(e["Time"]))
    artifact = into / "go-test-events-81"
    (artifact / "database-cost").mkdir(parents=True, exist_ok=True)
    write_events(artifact / ("events-" + source.name), stream)
    (artifact / "database-cost" / source.name).write_text(source.read_text())
    start = int(first) - 60
    name = "daemon-go / daemon-go-race (leg 3)"
    job = {"id": 81, "run_id": 9000000020, "run_attempt": 1, "name": name,
           "head_sha": "0" * 40, "status": "completed", "conclusion": "success", "started_at": iso(start)[:19] + "Z",
           "completed_at": iso(start + seconds)[:19] + "Z",
           "steps": timed_steps(start, start + seconds, skipped_restores(os.environ["DATABASE_COST_REPO"], name))}
    (into / "jobs-page-1.json").write_text(json.dumps({"total_count": 1, "jobs": [job]}))
    (into / "run.json").write_text(json.dumps({"id": 9000000020, "event": "pull_request", "head_sha": "0" * 40,
                                               "run_attempt": 1}))


def stock_figures(args):
    """stock-figures <span file>: what a template's stock wrote, from the span lines alone (Appendix
    B item 10): the inline clones (a create of database=test that names its test), the clones made
    ahead (background=true, no test), the takes, how many databases made ahead a take took and how
    many none did (the spares), how many creates there were beyond one for each database made
    ahead, the seconds of the inline creates and the takes (the tests' path) and of the creates
    made ahead (off it), each summed in line order to two decimals, and the checkpoints requested:
    two for each create that did not fail and one for each drop that did not."""
    spans = [json.loads(line) for line in Path(args[0]).read_text().split("\n") if line.strip()]

    def inline(span):
        return span["kind"] == "create" and span.get("attrs", {}).get("database") == "test" and span["test"] != ""

    def ahead(span):
        return span["kind"] == "create" and span.get("attrs", {}).get("background") is True and span["test"] == ""

    made = [span["attrs"]["db"] for span in spans if ahead(span)]
    taken = {span["attrs"]["db"] for span in spans if span["kind"] == "take"}
    on = sum(span["seconds"] for span in spans if inline(span) or span["kind"] == "take")
    off = sum(span["seconds"] for span in spans if ahead(span))
    creates = sum(1 for span in spans if span["kind"] == "create" and not span["error"])
    drops = sum(1 for span in spans if span["kind"] == "drop" and not span["error"])
    print(sum(1 for span in spans if inline(span)), len(made), sum(1 for span in spans if span["kind"] == "take"),
          len(taken & set(made)), len(set(made) - taken), len(made) - len(set(made)), f"{on:.2f}", f"{off:.2f}",
          2 * creates + drops)


def drop_job(args):
    """drop-job <dir> <name>: the dir's jobs pages without the job of that name."""
    for path in sorted(Path(args[0]).glob("jobs-page-*.json")):
        page = json.loads(path.read_text())
        kept = [job for job in page["jobs"] if job["name"] != args[1]]
        page["total_count"] -= len(page["jobs"]) - len(kept)
        page["jobs"] = kept
        path.write_text(json.dumps(page))


def changes(args):
    """changes <run dir> <job id> <log>: the run's `changes` job as collect keeps it: a job of that
    name on its first jobs page, which ran for the minute ending one minute before the page's first
    job started, and the log copied byte for byte as job-<job id>.log."""
    into, job_id, log = Path(args[0]), int(args[1]), Path(args[2])
    path = into / "jobs-page-1.json"
    page = json.loads(path.read_text())
    first = page["jobs"][0]
    start = epoch(first["started_at"]) - 120
    page["jobs"].append({"id": job_id, "run_id": first.get("run_id"), "run_attempt": first.get("run_attempt"),
                         "name": "changes", "head_sha": first.get("head_sha"), "status": "completed",
                         "conclusion": "success", "started_at": iso(start)[:19] + "Z",
                         "completed_at": iso(start + 60)[:19] + "Z", "steps": timed_steps(start, start + 60)})
    page["total_count"] += 1
    path.write_text(json.dumps(page))
    (into / f"job-{job_id}.log").write_bytes(log.read_bytes())


def job_result(args):
    """job-result <run dir> <name> <result JSON>: replace only that job's status and conclusion."""
    directory, name, result = Path(args[0]), args[1], json.loads(args[2])
    for path in sorted(directory.glob("jobs-page-*.json")):
        page = json.loads(path.read_text())
        for job in page["jobs"]:
            if job["name"] == name:
                for field in ("status", "conclusion"):
                    if field in result:
                        job[field] = result[field]
                    else:
                        job.pop(field, None)
        path.write_text(json.dumps(page))


def run_fields(directory, **fields):
    """The run.json and every job of the jobs pages of a collected run, with the fields set."""
    run = json.loads((directory / "run.json").read_text())
    (directory / "run.json").write_text(json.dumps({**run, **fields}))
    for path in sorted(directory.glob("jobs-page-*.json")):
        page = json.loads(path.read_text())
        page["jobs"] = [{**job, **fields} for job in page["jobs"]]
        path.write_text(json.dumps(page))


def rerun(args):
    """rerun <run dir> <dest>: the run's whole re-run as collect keeps it: a copy whose run.json and
    jobs name attempt 2, every time, artifact and log the same."""
    dest = Path(args[1])
    shutil.copytree(args[0], dest)
    run_fields(dest, run_attempt=2)


def set_head(args):
    """set-head <run dir> <sha>: the run's run.json and every job name that head."""
    run_fields(Path(args[0]), head_sha=args[1])


def kept_cases(args):
    """kept-cases <into> <repo> <checkout log> [variant]: two attempts per side with generated URL
    UUIDs, loopback ports and credential-request hashes, the truncated and extra-length UUIDs that
    TestAnIssuesHandoffBodiesRead names (planned.ID[:8], planned.ID + "0"), stable IDs in the same
    families, and repeated raw names. Only the variant's named case or outcome changes."""
    into, repo, log = Path(args[0]), args[1], args[2]
    variant = args[3] if len(args) > 3 else ""
    stable_uuid = "00000000-0000-4000-8000-000000000001"
    refused = "TestAnIssuesHandoffBodiesRead/an_id_that_is_not_a_UUID_is_refused"
    # Each handoff family: how the test builds the id from a generated UUID, and a stable id of its form.
    handoff = {"prefix": (lambda uuid: uuid[:8], "cafef00d"),
               "long": (lambda uuid: uuid + "0", "00000000-0000-4000-8000-0000000000010")}
    for side_n, side in enumerate(("before", "after")):
        for attempt in (1, 2):
            after = side == "after"
            number = 1000 + side_n * 100 + attempt * 10
            port = 31000 + side_n * 100 + attempt
            url = f"TestURLs/http://127.0.0.1:{port}/issues/"
            uuids = [f"{number + n:08x}-0000-4000-8000-{number + n:012x}" for n in range(2)]
            if variant == "lost-generated" and after and attempt == 2:
                uuids.pop()
            if variant == "lost-static-uuid" and after:
                uuids.append(f"{number + 2:08x}-0000-4000-8000-{number + 2:012x}")
            else:
                uuids.append(stable_uuid)
            names = ["TestURLs", "TestCredential", "TestKept"]
            names += [url + uuid for uuid in uuids]
            stable_hash = "b" * 64 if variant == "replace-static-hash" and after else "a" * 64
            names += [f"TestCredential/request_{number:064x}", f"TestCredential/request_{stable_hash}"]
            names += ["TestAnIssuesHandoffBodiesRead", refused, f"{refused}/not-a-uuid"]
            generated = {}
            for family, (made, stable_id) in handoff.items():
                uuids = [f"{0xabc00000 + number + n:08x}-0000-4000-8000-{number + n:012x}" for n in (20, 21, 22)]
                ids = [made(uuid) for uuid in uuids[:2]]
                if variant == f"lost-{family}" and after and attempt == 2:
                    ids.pop()
                generated[family] = f"{refused}/{ids[0]}"
                ids.append(made(uuids[2]) if variant == f"lost-static-{family}" and after else stable_id)
                names += [f"{refused}/{id_}" for id_ in ids]
            if not (variant == "lost-one" and after and attempt == 2):
                names.append("TestKept/required")
            if variant == "extra-pass" and after:
                names.append("TestNewPassing")
            tests = [{"name": name, "elapsed": 0.01} for name in names]
            for test in tests:
                if after and attempt == 2:
                    for family, result in (("prefix", "fail"), ("long", "skip")):
                        if variant == f"{result}-{family}" and test["name"] == generated[family]:
                            test["result"] = result
                if test["name"] != "TestKept/required":
                    continue
                if variant in ("skip-one", "fail-one") and after and attempt == 2:
                    test["result"] = variant.split("-")[0]
                if variant == "swapped-outcomes" and ((not after and attempt == 2) or (after and attempt == 1)):
                    test["result"] = "fail"
            count = 1 if variant == "lost-raw-repeat" and after and attempt == 2 else 2
            tests += [{"name": "TestRepeated/required", "at": 2 + n, "elapsed": 0.01} for n in range(count)]
            head = ("b" if after else "a") * 40
            if variant == "mixed-heads" and after and attempt == 2:
                head = "c" * 40
            spec = {"run": 9000000100 + side_n,
                    "attempt": 1 if variant == "same-attempt" and after else attempt, "head": head,
                    "jobs": [{"id": 91, "name": "envoy-go-race-api / envoy-go-race-api (leg 1)",
                              "start": "2026-12-05T10:00:00Z", "seconds": 20,
                              "binaries": [{"package": "packages/envoy/internal/dispatch/api", "at": 1, "wall": 10,
                                            "tests": tests}]}]}
            directory = into / side / f"run-{attempt}"
            spec_file = into / f"{side}-{attempt}.json"
            into.mkdir(parents=True, exist_ok=True)
            spec_file.write_text(json.dumps(spec))
            synth([str(directory), str(spec_file), repo])
            changes([str(directory), "90", log])


def section(args):
    """section <doc> <heading>: the lines of the document from the `## <heading>` line to the next
    `## ` line."""
    out, inside = [], False
    for line in Path(args[0]).read_text().split("\n"):
        if line.startswith("## "):
            inside = line == "## " + args[1]
        if inside:
            out.append(line)
    print("\n".join(out))


def pad_spans(args):
    """pad-spans <span file> <MiB>: that many MiB appended to the file of span lines with no start,
    which read_spans drops, each line 1 KiB and like the file's first line, written a MiB at a time,
    so this holds no more than a MiB of them."""
    path, mib = Path(args[0]), int(args[1])
    with open(path) as f:
        base = json.loads(f.readline())
    base.pop("start")
    base.update(kind="create", key="pad", pad="")
    head = json.dumps(base, separators=(",", ":"))
    base["pad"] = "x" * (1024 - len(head) - 1)
    line = json.dumps(base, separators=(",", ":")) + "\n"
    assert len(line) == 1024, len(line)
    block = (line * 1024).encode()
    with open(path, "ab") as f:
        for _ in range(mib):
            f.write(block)


def mark_execution(args):
    """mark-execution <events file> <package> cached|no-tests|failed-build: the line go test -json
    prints for an execution that ran no binary of the package, before its terminal event: `ok
    <package> (cached)`, `? <package> [no test files]` or `FAIL <package> [build failed]`."""
    path, package, how = args
    items = events(path)
    index = max(i for i, e in enumerate(items) if e.get("Package") == package and not e.get("Test")
                and e.get("Action") in ("pass", "fail", "skip"))
    output = {"cached": f"ok  \t{package}\t(cached)\n", "no-tests": f"?   \t{package}\t[no test files]\n",
              "failed-build": f"FAIL\t{package} [build failed]\n"}[how]
    items.insert(index, {"Time": items[index]["Time"], "Action": "output", "Package": package, "Output": output})
    write_events(path, items)


def plant_empty(args):
    """plant-empty <events file> <package> <time>: an event file of one execution of the package that
    found no test file, as go test -json writes it: its start, its `?` line and its skip."""
    path, package, moment = args
    write_events(path, [{"Time": moment, "Action": "start", "Package": package},
                        {"Time": moment, "Action": "output", "Package": package,
                         "Output": f"?   \t{package}\t[no test files]\n"},
                        {"Time": moment, "Action": "skip", "Package": package, "Elapsed": 0}])


def restore_variant(args):
    """restore-variant <log> <out> <variant>: the job log with what its first actions/cache/restore
    step's group shows after its ##[endgroup], up to the next step's group, replaced: `none` by
    nothing (no restore line); `miss` by the line src/restoreImpl.ts of actions/cache at 55cc8345
    prints for a miss, `Cache not found for input keys: <key>, <restore keys>`, of the group's own
    inputs; `fail-miss` by the error with which it fails the step where fail-on-cache-miss is set,
    `##[error]Failed to restore cache entry. Exiting as fail-on-cache-miss is set. Input key:
    <key>`, with the group's fail-on-cache-miss input true; and `no-group` drops the whole group.
    The lines are made from that source's text, at the time of the first line they stand in for:
    no CI run printed them."""
    path, out, variant = Path(args[0]), Path(args[1]), args[2]
    lines = path.read_bytes().decode("utf-8").split("\n")
    stamp = re.compile(r"^(\ufeff?\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d+Z )(.*)$")
    start = next(i for i, line in enumerate(lines) if "##[group]Run actions/cache/restore@" in line)
    close = next(i for i in range(start, len(lines)) if "##[endgroup]" in lines[i])
    after = next((i for i in range(close + 1, len(lines)) if "##[group]Run " in lines[i]), len(lines))
    inputs = {}
    for line in lines[start:close]:
        found = stamp.match(line)
        if found and found.group(2).startswith("  ") and ": " in found.group(2):
            name, _, value = found.group(2).strip().partition(": ")
            inputs[name] = value
    moment = stamp.match(lines[close + 1]).group(1)
    group = lines[:close + 1]
    if variant == "no-group":
        kept = lines[:start] + lines[after:]
    elif variant == "none":
        kept = group + lines[after:]
    elif variant == "miss":
        kept = group + [f"{moment}Cache not found for input keys: {inputs['key']}, {inputs['restore-keys']}"] + lines[after:]
    elif variant == "fail-miss":
        group = lines[:start] + [line.replace("fail-on-cache-miss: false", "fail-on-cache-miss: true")
                                 for line in lines[start:close + 1]]
        kept = group + [f"{moment}##[error]Failed to restore cache entry. Exiting as fail-on-cache-miss is set. "
                        f"Input key: {inputs['key']}"] + lines[after:]
    out.write_bytes("\n".join(kept).encode("utf-8"))


def same_tables(args):
    """Compare the retained numeric/table regression without pinning incidental prose."""
    parsed = [tables(path)[0] for path in args]
    canonical = [{title: (columns, [row for _, row in rows]) for title, (columns, rows) in held.items()}
                 for held in parsed]
    print("true" if canonical[0] == canonical[1] else "false")


def consistent(args):
    """Check's only failures must be the report's explicit, independently listed evidence gaps."""
    doc, status, output = args
    found, _ = tables(doc)
    expected = {"check: " + row[0] for _, row in found["Lacks"][1]}
    actual = {line for line in output.splitlines() if line.startswith("check: ")
              and not re.fullmatch(r"check: \d+ failures", line) and not line.startswith("check: " + doc)}
    print("true" if actual == expected and int(status) == bool(expected) else "false")


def retained_controls(args):
    """Constructed controls through the existing reader, never a captured/native measurement."""
    import copy
    import subprocess
    root, repo = Path(args[0]), args[1]
    root.mkdir(parents=True, exist_ok=True)
    dc, _ = reader_tree(repo)
    package = "packages/envoy/internal/dispatch/store"
    job_name = "envoy-go-race / envoy-go-race (leg 5)"
    checks = 0

    def require(condition, label):
        nonlocal checks
        if not condition:
            raise AssertionError(label)
        checks += 1
        print("  PASS: retained " + label)

    def entry(kind, at, success=True, **fields):
        return {"at": at, "stmt_seconds": 0.05, "created" if kind == "create" else "dropped": success, **fields}

    def refusal(kind, at, line, code="55006"):
        return entry(kind, at, False, sqlstate=code, pg_file="dbcommands.c", pg_line=line,
                     pg_routine="createdb" if kind == "create" else "dropdb")

    def span(kind, at, name, entries=None, **attrs):
        result = {"kind": kind, "at": at, "seconds": 1, "test": "TestA",
                  "attrs": {"database": "test", "db": name, **attrs}}
        if entries is not None:
            result["attrs"].update(statement="ran" if entries else "not run", statements=entries)
        return result

    base = {"run": 9000000088, "jobs": [{"id": 71, "name": job_name,
            "start": "2026-12-04T10:00:00Z", "seconds": 100, "binaries": [{
            "package": package, "at": 10, "wall": 40, "server": "aaaaaaaaaaaa",
            "readings": [[1, 2, 3, 4], [5, 6, 7, 8]], "tests": [{"name": "TestA", "elapsed": 30}],
            "spans": [
                dict(span("create", 1, "build", [entry("create", 1.1)], database="template"), error=True),
                span("create", 4, "d", [entry("create", 4.1)]),
                span("drop", 6, "d", [refusal("drop", 6.1, 1791), refusal("drop", 6.2, 1791),
                                      entry("drop", 6.3)], attempts=99),
                {"kind": "rename", "at": 8, "seconds": 0.1, "attrs": {"old_db": "build", "new_db": "final"}},
                span("drop", 9, "final", [entry("drop", 9.1)]), span("create", 11, "not-run", []),
                span("create", 13, "absent", [refusal("create", 13.1, 1407)]),
                span("drop", 15, "absent", [entry("drop", 15.1)])]}]}]}

    def row_change(directory, fn):
        path = next(iter(sorted(directory.glob("go-test-events-71/cpu/*.json"))))
        row = json.loads(path.read_text())
        fn(row)
        path.write_text(json.dumps(row))

    def render(label, spec=None, mutate=None):
        spec = copy.deepcopy(spec or base)
        directory = root / label
        source = directory.with_suffix(".json")
        source.write_text(json.dumps(spec))
        synth([str(directory), str(source), repo])
        users = directory / "users.txt"
        dirs = sorted({b["package"] for j in spec["jobs"] for b in j.get("binaries", [])})
        users.write_text("".join(p + "\tboth\n" for p in dirs))
        if mutate:
            mutate(directory)
        flags = ["--into", str(directory), "--users", str(users), "--run", "9000000088", "--repo", repo]
        document, model = dc.build_document(dc.parse(["report", *flags]))
        path = directory / "report.md"
        path.write_text(document.text())
        return directory, path, document, model

    def checked(record):
        directory, path, _, _ = record
        done = subprocess.run([sys.executable, os.environ["DATABASE_COST_READER"], "check", "--doc", str(path),
                               "--into", str(directory), "--users", str(directory / "users.txt"), "--repo", repo],
                              text=True, capture_output=True, check=False)
        return done.returncode, done.stdout + done.stderr

    good = render("ordered")
    ex = good[3].run.executions[0]
    require(ex.figures["checkpoints requested"] == 6, "CREATE survives helper failure; ordered refusals and rename count once")
    require([op["requests"] for op in ex.operations] == [2, 2, 0, 0, 1, 1, 0, 0], "attempts=99 cannot replace recorded outcomes")
    require(ex.figures["templates made"] == 1 and ex.figures["clones from template"] == 1, "not-run/refused creates fabricate no database")
    require(checked(good)[0] == 0, "complete constructed evidence passes the real check command")
    for version, version_num in (("18.6 (Debian 18.6-1.pgdg12+2)", 180006), ("18.7 (Debian 18.7-1.pgdg13+5)", 180007)):
        for site in dc.PG_SITES["sites"]:
            _, kind, code, file, routine, line = site
            sample = copy.deepcopy(ex)
            sample.spans = [copy.deepcopy(ex.spans[1])]
            s = sample.spans[0]
            s["kind"] = kind
            s["attrs"] = {"db": "refused", "statement": "ran", "statements": [{
                "stmt_start": s["start"], "stmt_seconds": 0.1, "created" if kind == "create" else "dropped": False,
                "sqlstate": code, "pg_file": file, "pg_routine": routine, "pg_line": line}]}
            for reading in (sample.row["postgres"][0]["before"], sample.row["postgres"][0]["after"]):
                reading.update(server_version=version, server_version_num=version_num)
            dc.compute_job_lifetimes([sample])
            require(sample.operations[0]["requests"] == 0, version + " " + site[0] + " exact source site")
            s["attrs"]["statements"][0]["pg_line"] = line + 1
            dc.compute_job_lifetimes([sample])
            require(isinstance(sample.operations[0]["requests"], str), site[0] + " adjacent line is not the ereport start")
    for file, line, want in (("dbcommands.c", 977, 0), ("copydir.c", 617, 1), ("dbcommands.c", None, 1)):
        spec = copy.deepcopy(base)
        failure = entry("create", 1.1, False, sqlstate="42501", pg_file=file, pg_line=line, pg_routine="createdb")
        spec["jobs"][0]["binaries"][0]["spans"] = [span("create", 1, "refused", [failure])]
        require(checked(render("create-permission-" + str(checks), spec))[0] == want,
                "CREATE 42501 needs exact pre-checkpoint location, not SQLSTATE alone")
    def mapped_image(directory):
        row_change(directory, lambda row: [reading.update(server_version=None, server_version_num=180006,
                   service_image=dc.PG_SITES["builds"][0]["images"][0])
                   for reading in (row["postgres"][0]["before"], row["postgres"][0]["after"])])
    require(checked(render("mapped-image", mutate=mapped_image))[0] == 0,
            "an explicitly mapped pinned image supports the exact package-source domain")
    for name, view in (("pg16.2-nonzero.json", "bgwriter"), ("pg17.5-nonzero.json", "checkpointer")):
        # These immutable producer captures arrive with the Go support snapshot. Repeating one
        # reading here is a constructed delta control, not a captured before/after measurement.
        capture = json.loads((Path(repo) / ".github/scripts/testdata/database-cost/pod-b3" / name).read_text())
        ident = capture["ident"].split("\t")
        values = capture[view].split("\t")[1 if view == "bgwriter" else 0:]
        old = {"server_version_num": int(capture["probe"].split("\t")[0]), "server_version": ident[3],
               "system_identifier": ident[0],
               "instance_id": dc.hashlib.sha256("\n".join(ident[:3]).encode()).hexdigest()[:12],
               "source": "pg_stat_bgwriter" if view == "bgwriter" else "pg_stat_checkpointer",
               "num_timed": int(values[0]), "num_requested": int(values[1]), "num_done": None,
               "write_time": float(values[2]), "sync_time": float(values[3]), "buffers_written": int(values[4]),
               "stats_reset": values[5], "wal_insert_lsn": values[6]}
        result = dc.deltas(old, copy.deepcopy(old))
        require(result["done"] == "not read: no num_done before PostgreSQL 18" and result["requested"] == 0,
                name + " unavailable num_done stays unknown without crash or guessed zero")
        old["num_done"] = 0
        require(dc.deltas(old, copy.deepcopy(old))["done"] == "not read: no num_done before PostgreSQL 18",
                name + " cannot acquire an unavailable counter by inserting zero")
    for fields in ({"pg_file": "copydir.c"}, {"pg_routine": "copydir"}, {"pg_line": 1890}, {"pg_line": None}, {"sqlstate": "57014"}):
        spec = copy.deepcopy(base)
        spec["jobs"][0]["binaries"][0]["spans"][2]["attrs"]["statements"][0].update(fields)
        status, output = checked(render("location-" + str(checks), spec))
        require(status == 1 and "pre-checkpoint" in output, "unknown failure location refuses check credit")
    for version in ("18", "18.7", "18.7 (Debian 18.7-1.pgdg12+2)", "18.7-1~20261208.0843.g3831dc67052"):
        def wrong_build(directory, version=version):
            row_change(directory, lambda row: [reading.update(server_version=version)
                       for reading in (row["postgres"][0]["before"], row["postgres"][0]["after"])])
        require(checked(render("build-" + str(checks), mutate=wrong_build))[0] == 1, "unverified build " + version + " stays unknown")
    spec = copy.deepcopy(base)
    spec["jobs"][0]["binaries"][0]["spans"][2]["attrs"]["statements"][0].pop("dropped")
    require(checked(render("nonreturning", spec))[0] == 1, "nonreturning Statement is unknown, never not run")
    spec = copy.deepcopy(base)
    spec["jobs"][0]["binaries"][0]["spans"].append(span("drop", 18, "unseen", [entry("drop", 18.1)]))
    require(checked(render("unseen-drop", spec))[0] == 1, "successful drop without lifetime is not guessed zero")
    spec = copy.deepcopy(base)
    spec["jobs"][0]["binaries"][0]["spans"][1]["attrs"]["strategy"] = "wal_log"
    require(render("wal-log", spec)[3].run.executions[0].figures["checkpoints requested"] == 4, "known WAL_LOG removes only its CREATE requests")
    for field, value, reason in (("instance_id", "bbbbbbbbbbbb", "two runs"), ("stats_reset", "later", "stats_reset"),
            ("num_requested", -1, "invalid"), ("num_requested", 1, "went back"), ("num_requested", None, "invalid"),
            ("write_time", float("nan"), "invalid"), ("sync_time", float("inf"), "invalid"),
            ("num_done", True, "invalid"), ("num_done", 2.5, "non-integer"),
            ("num_timed", -1, "invalid"), ("buffers_written", None, "invalid")):
        def mutate(directory, field=field, value=value):
            row_change(directory, lambda row: row["postgres"][0]["after"].update({field: value}))
        status, output = checked(render("counter-" + str(checks), mutate=mutate))
        require(status == 1 and reason in output, "counter guard " + field + " " + repr(value))
    tampered = render("tampered-counter", mutate=lambda d: row_change(d, lambda row:
                      row["postgres"][0]["after"].update(num_requested=None)))
    set_cell([str(tampered[1]), "Database cost by package and job", "server num_requested delta", "0", package, "envoy-go-race"])
    status, output = checked(tampered)
    require(status == 1 and "server num_requested delta is '0' in the document" in output,
            "a manual zero cannot replace an unknown counter")
    def no_times(directory):
        row_change(directory, lambda row: [reading.pop(key) for reading in
                   (row["postgres"][0]["before"], row["postgres"][0]["after"]) for key in ("read_start", "read_end")])
    historical = render("historical-window", mutate=no_times)
    require(checked(historical)[0] == 1 and "no actual counter" in historical[2].text(), "read_s cannot fabricate wall-clock times")
    require("no reading recorded" in render("missing-postgres", mutate=lambda d: row_change(d, lambda r: r.pop("postgres")))[2].text(),
            "pid without postgres is not an observed empty server set")
    empty = copy.deepcopy(base)
    empty["jobs"][0]["binaries"][0].update(spans=[])
    empty["jobs"][0]["binaries"][0].pop("server")
    require(checked(render("empty-postgres", empty))[0] == 0, "explicit postgres: [] is a complete empty observation")
    own_spec = copy.deepcopy(base)
    own_binary = own_spec["jobs"][0]["binaries"][0]
    own_binary["server"] = None
    own_binary["tests"][0]["elapsed"] = 35
    absolute = epoch(own_spec["jobs"][0]["start"]) + own_binary["at"]
    for phase, at, source in (("before", 0.3, ex.row["postgres"][0]["before"]),
                              ("after", 30.3, ex.row["postgres"][0]["after"])):
        reading = dict(source, instance_id="bbbbbbbbbbbb", read_start=absolute + at - 0.2, read_end=absolute + at - 0.1)
        own_binary["spans"].append({"kind": "server_reading", "at": at, "seconds": 0, "test": "TestA",
                                   "attrs": {"server": "own:bbbbbbbbbbbb", "phase": phase, "reading": reading}})
    own_record = render("own-read-intervals", own_spec)
    require(checked(own_record)[0] == 0 and own_record[3].run.executions[0].figures["checkpoints requested"] == 6,
            "published own Counters.read_start/read_end drive attribution independently of span.start")
    legacy_own = copy.deepcopy(own_spec)
    for marker in legacy_own["jobs"][0]["binaries"][0]["spans"][-2:]:
        marker["attrs"]["reading"].pop("read_start")
        marker["attrs"]["reading"].pop("read_end")
    legacy_record = render("own-without-read-times", legacy_own)
    require(checked(legacy_record)[0] == 1 and "own-server read window" in legacy_record[2].text(),
            "post-query span.start cannot manufacture missing own read boundaries or a service fallback")
    failed_own = copy.deepcopy(own_spec)
    marker = failed_own["jobs"][0]["binaries"][0]["spans"][-1]
    marker["error"] = True
    marker["attrs"]["reading"] = {"server_version_num": 0, "system_identifier": "", "instance_id": "", "source": "",
        "num_timed": 0, "num_requested": 0, "num_done": None, "write_time": 0, "sync_time": 0,
        "buffers_written": 0, "stats_reset": "", "wal_insert_lsn": None, "unread": "timeout",
        "read_start": absolute + 30.1, "read_end": absolute + 30.2}
    failed_record = render("own-failed-attempt", failed_own)
    failed_server = next(s for s in failed_record[3].run.executions[0].servers if s.get("key") == "own:bbbbbbbbbbbb")
    require(checked(failed_record)[0] == 1 and f"{absolute + 30.2:.6f}" in dc.counter_times(failed_server),
            "Unread own readings retain the producer's actual attempted interval without gaining counter credit")

    # A constructed overlap control, not the historical B15 invocation rows.
    two = copy.deepcopy(base)
    two["jobs"][0]["binaries"] = [
        {"package": package, "at": 10, "wall": 10, "server": "aaaaaaaaaaaa", "readings": [[0, 0, 0, 0], [1, 1, 1, 1]], "spans": []},
        {"package": package, "at": 10, "wall": 30, "server": "aaaaaaaaaaaa", "readings": [[0, 0, 0, 0], [1, 1, 1, 1]],
         "spans": [span("create", 3, "inside"), dict(span("create", 9, "straddles"), seconds=2), span("create", 20, "outside")]}]
    bounds = render("bounds", two)
    a, b = bounds[3].run.executions
    require(a.servers[0]["other_requests"] == "2–4 (bound: straddling statements)", "other requests are finite L–U, separate from overlap counts")
    op = b.operations[0]
    require(dc.requests_in([op], [(op["start"], op["end"])] * 2) == "2 (exact)", "operation in two union parts counts once")
    middle = (op["start"] + op["end"]) / 2
    require(dc.requests_in([op], [(op["start"], middle), (middle, op["end"])]) == "2 (exact)",
            "adjacent union parts establish containment without counting the operation twice")
    inside = copy.deepcopy(two)
    inside["jobs"][0]["binaries"][1]["spans"][1].update(at=8, seconds=1)
    require(render("all-inside", inside)[3].run.executions[0].servers[0]["other_requests"] == "4 (exact)",
            "moving the straddler fully inside yields an exact figure")
    unknown = copy.deepcopy(two)
    unknown["jobs"][0]["binaries"][1]["spans"][0]["error"] = True
    require(render("unknown-other", unknown)[3].run.executions[0].servers[0]["other_requests"].startswith("not read:"),
            "an unknown-outcome operation inside another binary's window is a gap")
    require(str(dc.summed([a, b])["server num_done delta"]).startswith("not summed: overlapping"), "overlapping counter windows are not summed")
    def second_service(directory):
        def update(row):
            second = copy.deepcopy(row["postgres"][0])
            second.update(var="BROKER_TEST_DATABASE_URL", vars=["BROKER_TEST_DATABASE_URL"], instance_id="bbbbbbbbbbbb")
            for side in ("before", "after"):
                second[side]["instance_id"] = "bbbbbbbbbbbb"
            row["postgres"].append(second)
        row_change(directory, update)
    separated = render("separated", two, second_service)
    require([s["others"] for s in separated[3].run.executions[0].servers] == [1, 0], "server X has one overlapping binary, Y none")
    require("ambiguous server" in render("ambiguous", mutate=second_service)[2].text(), "unnamed statements never select the first of two services")
    disjoint = copy.deepcopy(two)
    disjoint["jobs"][0]["binaries"][1]["at"] = 30
    require(dc.summed(render("disjoint", disjoint)[3].run.executions)["server num_done delta"] == 2, "disjoint counter windows can be added")
    def overlapping_reads(directory):
        path = sorted(directory.glob("go-test-events-71/cpu/*.json"))[1]
        row = json.loads(path.read_text())
        row["postgres"][0]["before"].update(read_start=a.row["start"], read_end=a.row["start"] + 0.001)
        path.write_text(json.dumps(row))
    require(str(dc.summed(render("read-overlap", disjoint, overlapping_reads)[3].run.executions)["server num_done delta"]).startswith("not summed"),
            "disjoint binaries with overlapping counter-read envelopes are not summed")

    phases = copy.deepcopy(base)
    api = copy.deepcopy(base["jobs"][0])
    api.update(id=91, name="envoy-go-race-api / envoy-go-race-api (leg 3)")
    api["binaries"][0].update(package="packages/envoy/internal/dispatch/api",
                              tests=[{"name": "TestA", "at": 2, "elapsed": 10, "paused": True}])
    facts = copy.deepcopy(base["jobs"][0])
    facts.update(id=92, name="envoy-go / envoy-go (leg 5)")
    facts["binaries"][0].update(package="packages/envoy/internal/dispatch/legionfacts",
        tests=[{"name": "TestReadClosedInReadsTheClosedFactsIndex", "elapsed": 20}],
        spans=[{"kind": "seed", "at": 1, "seconds": 3, "test": "TestReadClosedInReadsTheClosedFactsIndex"},
               {"kind": "seed", "at": 2, "seconds": 3, "test": "TestReadClosedInReadsTheClosedFactsIndex"}])
    phases["jobs"][0]["binaries"][0].update(
        tests=[{"name": "TestA", "at": 2, "elapsed": 10, "paused": True}, {"name": "TestB", "at": 4, "elapsed": 10, "paused": True}],
        spans=[span("create", 1, "a"), {"kind": "migrate", "at": 3, "seconds": 3, "test": "TestA", "attrs": {"db": "a"}},
               span("drop", 20, "a"), dict(span("create", 3, "b"), test="TestB"),
               {"kind": "migrate", "at": 5, "seconds": 3, "test": "TestB", "attrs": {"db": "b"}},
               dict(span("drop", 22, "b"), test="TestB")])
    phases["jobs"] += [api, facts]
    p = render("phases", phases)
    title, phase1 = "Database cost by package and job", "phase 1: the API's parallel phase"
    original = [row for row in dc.parse_tables(p[2].text())[title][1] if row[0] == phase1]
    api_execution = next(e for e in p[3].run.executions if e.job.id == 91)
    api_execution.tests["TestA"]["elapsed"] = 0.2
    require(dc.phase_figures(api_execution, {"TestA"}, "parallel")["database wall s"] <= 0.2,
            "parallel share is capped per test, even when the phase/elapsed ratio exceeds one")
    leg1 = copy.deepcopy(api)
    leg1.update(id=93, name="envoy-go-race-api / envoy-go-race-api (leg 1)")
    phases["jobs"].append(leg1)
    q = render("phases-extra-leg", phases)
    require(original == [row for row in dc.parse_tables(q[2].text())[title][1] if row[0] == phase1], "adding API leg 1 changes no phase-1 figure")
    columns, rows = dc.parse_tables(p[2].text())[title]
    phase_rows = {row[0]: dict(zip(columns, row)) for row in rows[:3]}
    require(phase_rows["phase 2: the legionfacts seed"]["elapsed s"] == "4.00", "seed domain uses the operation union")
    require(float(phase_rows["phase 3: the dispatch/store migration tests"]["elapsed s"]) < 20, "migration windows use union wall time, create and cleanup included")
    require(phase_rows["phase 3: the dispatch/store migration tests"]["checkpoints requested"] == "6", "phase consumers share complete CREATE/DROP outcomes")
    require("own requests outside" in p[2].text() and "whole recorded server counter envelope" in p[2].text(), "outside work and raw counter envelopes have separate cells")
    def no_cont(directory):
        for path in directory.glob("go-test-events-91/*.jsonl"):
            write_events(path, [event for event in events(path) if event.get("Action") != "cont"])
    status, output = checked(render("phase-without-cont", phases, no_cont))
    require(status == 1 and "cont/terminal" in output, "missing phase timing refuses the real check command")
    job = copy.copy(ex.job)
    line = {"var": "DISPATCH_TEST_DATABASE_URL", "vars": ["DISPATCH_TEST_DATABASE_URL"], "instance_id": "a", "stats_reset": "", "wal_insert_lsn": "0/100"}
    second = dict(line, var="BROKER_TEST_DATABASE_URL", vars=["BROKER_TEST_DATABASE_URL"], instance_id="b")
    for first, last in (([line], [line, second]), ([line, second], [line])):
        job.service = {"before": {"names": [line["var"], second["var"]], "lines": first},
                       "after": {"names": [line["var"], second["var"]], "lines": last}}
        result = dc.service_wal(job)
        require(len(result) == 2 and any(isinstance(v, str) and "not read" in v for _, v in result), "WAL services missing on either side stay visible and unknown")
    require("stats_reset" in dc.wal_window(line, dict(line, stats_reset="reset")), "WAL reset is not valid byte evidence")
    print(f"retained controls: {checks} passed")


def diagnostic_cut_controls(args):
    """Ordinary timing diagnosis is optional; supplied evidence and design-trial pairs are not."""
    import subprocess
    root, repo = Path(args[0]), args[1]
    root.mkdir(parents=True, exist_ok=True)
    dc, _ = reader_tree(repo)
    repository = dc.Repo(repo)
    package = "packages/envoy/internal/dispatch/store"
    job = "envoy-go-race / envoy-go-race (leg 5)"
    users = root / "users.txt"
    users.write_text(package + "\tboth\n")
    population = dc.Users(str(users), repository)
    checkout = Path(repo) / ".github/scripts/testdata/database-cost/main-tip/checkout-600918f7.txt"
    checks = 0

    def require(condition, label):
        nonlocal checks
        if not condition:
            raise AssertionError(label)
        checks += 1
        print("  PASS: diagnostic " + label)

    def make_run(side, attempt=1, lost=False):
        directory = root / side / f"run-{attempt}"
        spec = {"run": 9000000089, "attempt": attempt, "head": ("a" if side == "before" else "b") * 40,
                "jobs": [{"id": 71, "name": job, "start": "2026-12-04T10:00:00Z",
                          "seconds": 100 if side == "before" else 120, "binaries": [{
                              "package": package, "at": 10, "wall": 20 if side == "before" else 30,
                              "tests": [] if lost else [{"name": "TestA", "elapsed": 5}]}]}]}
        source = directory.parent / f"spec-{attempt}.json"
        directory.parent.mkdir(parents=True, exist_ok=True)
        source.write_text(json.dumps(spec))
        synth([str(directory), str(source), repo])
        changes([str(directory), "70", str(checkout)])
        return directory

    before, after = make_run("before"), make_run("after")
    flags = ["--into", str(before), "--users", str(users), "--repo", repo]
    pair = ["--cut", "Ordinary", package, job, "--before", str(before), "--after", str(after)]

    def invoke(command, path, extra=()):
        argv = [sys.executable, os.environ["DATABASE_COST_READER"], command, *flags, *extra]
        argv += ["--run", "9000000089"] if command == "report" else ["--doc", str(path)]
        result = subprocess.run(argv, text=True, capture_output=True, check=False)
        if command == "report" and result.returncode == 0:
            path.write_text(result.stdout)
        return result.returncode, result.stdout + result.stderr

    untimed = root / "unmeasured.md"
    require(invoke("report", untimed)[0] == 0, "an untimed ordinary cut needs no measurement flags")
    with untimed.open("a") as stream:
        stream.write("\nOrdinary cut Untimed is unmeasured: no run measured this cut.\n")
    require(invoke("check", untimed)[0] == 0, "an ordinary cut recorded as unmeasured does not fail check")
    require(dc.parse_tables(untimed.read_text())["Cuts"][1] == [], "unmeasured prose invents no timing row")

    diagnostic = root / "one-attempt.md"
    require(invoke("report", diagnostic, pair)[0] == 0, "one before/after attempt produces diagnosis")
    columns, rows = dc.parse_tables(diagnostic.read_text())["Cuts"]
    row = dict(zip(columns, rows[0], strict=True))
    require(row["before run 2 s"] == row["after run 2 s"] == "" and row["evidence"] == "diagnostic",
            "absent second attempts stay blank, not incomplete or zero")
    require(float(row["after less before s"]) > 0, "slower ordinary diagnosis retains its positive difference")
    require(invoke("check", diagnostic, pair)[0] == 0, "one-attempt ordinary diagnosis passes the real check")
    require(len(tables(diagnostic)[0]["The attempts of the cuts"][1]) == 2,
            "both supplied heads, runs and attempts remain visible")
    cut = dc.measure_cuts(dc.parse(["report", *flags, "--run", "9000000089", *pair]), repository, population)[0]
    require(dc.measured_cut_times([cut]) == {}, "one-attempt diagnosis cannot replace R2 paired work-selection evidence")

    tampered = root / "tampered.md"
    tampered.write_text(diagnostic.read_text())
    set_cell([str(tampered), "Cuts", "after s", "0", "Ordinary"])
    status, output = invoke("check", tampered, pair)
    require(status == 1 and "after s is '0'" in output, "a fabricated diagnostic figure still fails check")
    set_head([str(after), None])
    missing_head = root / "missing-head.md"
    require(invoke("report", missing_head, pair)[0] == 0, "missing source metadata remains readable")
    status, output = invoke("check", missing_head, pair)
    require(status == 1 and "runs name no one head" in output, "one-attempt diagnosis still needs its head")
    make_run("after", lost=True)
    lost = root / "lost.md"
    require(invoke("report", lost, pair)[0] == 0, "a lost test stays visible in diagnostic output")
    status, output = invoke("check", lost, pair)
    require(status == 1 and "ran before and not after" in output, "one-attempt diagnosis still refuses lost tests")
    make_run("after")
    job_result([str(after), job, '{"status":"completed","conclusion":"failure"}'])
    status, output = invoke("report", root / "failed.md", pair)
    require(status == 2 and "conclusion 'failure'" in output, "one-attempt figures still refuse a failed measured job")
    make_run("after")

    status, output = invoke("report", root / "trial-one.md", [*pair, "--trial", "Ordinary"])
    require(status == 2 and "whole-suite trial reads two runs" in output, "whole-suite design trials still need two runs")
    wal = root / "wal-one.md"
    require(invoke("report", wal, [*pair, "--wal-trial", "Ordinary"])[0] == 0, "incomplete WAL trial stays diagnostic")
    status, output = invoke("check", wal, [*pair, "--wal-trial", "Ordinary"])
    require(status == 1 and "finished cut holds two attempts" in output, "WAL design trials still need two attempts")

    make_run("before", 2)
    make_run("after", 2)
    paired = ["--cut", "Trial", package, job, "--before", str(before.parent), "--after", str(after.parent), "--trial", "Trial"]
    trial = root / "trial-two.md"
    require(invoke("report", trial, paired)[0] == 0, "complete two-run design trial produces diagnostic figures")
    require(invoke("check", trial, paired)[0] == 0, "complete design evidence passes despite slower after times")
    trial_cut = dc.measure_cuts(dc.parse(["report", *flags, "--run", "9000000089", *paired]), repository, population)[0]
    require(dc.measured_cut_times([trial_cut]) == {job: 120.0}, "complete paired work-selection evidence remains usable")
    print(f"diagnostic cut controls: {checks} passed")


def phase_peer_controls(args):
    """A dispatch/store migration phase read by the real report and check beside sibling package
    executions of its job. A sibling that ran no test binary (no test files, a cached result) is no
    request peer; a sibling that ran a binary without its wrapper row or span file still refuses
    the phase's other-request credit."""
    import subprocess
    root, repo = Path(args[0]), args[1]
    root.mkdir(parents=True, exist_ok=True)
    dc, _ = reader_tree(repo)
    store = "packages/envoy/internal/dispatch/store"
    lister = "packages/envoy/testdbcost/pgcounters"
    start = "2026-12-04T10:00:00Z"
    title, phase3 = "Database cost by package and job", "phase 3: the dispatch/store migration tests"
    others = "other binaries' checkpoint requests"
    phase_gap = "migrated phase: figure other binaries' checkpoint requests: not read:"
    checks = 0

    def require(condition, label):
        nonlocal checks
        if not condition:
            raise AssertionError(label)
        checks += 1
        print("  PASS: phase peers " + label)

    def span(kind, at, db, test):
        return {"kind": kind, "at": at, "seconds": 1, "test": test, "attrs": {"database": "test", "db": db}}

    def binary(package, at, wall, tests, spans=()):
        return {"package": package, "at": at, "wall": wall, "server": "aaaaaaaaaaaa",
                "readings": [[1, 2, 3, 4], [5, 6, 7, 8]], "tests": tests, "spans": list(spans)}

    migration = binary(store, 10, 40, [{"name": "TestA", "at": 2, "elapsed": 10, "paused": True},
                                       {"name": "TestB", "at": 4, "elapsed": 10, "paused": True}],
                       [span("create", 1, "a", "TestA"), {"kind": "migrate", "at": 3, "seconds": 3, "test": "TestA",
                                                          "attrs": {"db": "a"}},
                        span("drop", 20, "a", "TestA"), span("create", 3, "b", "TestB"),
                        {"kind": "migrate", "at": 5, "seconds": 3, "test": "TestB", "attrs": {"db": "b"}},
                        span("drop", 22, "b", "TestB")])

    def sibling(directory, name, package_dir, at, kind):
        """One more package execution of job 71, as go test -json writes it, with no wrapper row and
        no span file: a package with no test files, a cached result, or a binary that ran."""
        package, moment = module_path(repo, package_dir), epoch(start) + at
        output, terminal, tests = {"no tests": (f"?   \t{package}\t[no test files]\n", "skip", ()),
                                   "cached": (f"ok  \t{package}\t(cached)\n", "pass", ("TestCached",)),
                                   "ran": (None, "pass", ("TestRan",))}[kind]
        stream = [{"Time": iso(moment), "Action": "start", "Package": package}]
        for test in tests:
            stream += [{"Time": iso(moment + 0.1), "Action": "run", "Package": package, "Test": test},
                       {"Time": iso(moment + 0.4), "Action": "pass", "Package": package, "Test": test, "Elapsed": 0.3}]
        if output:
            stream.append({"Time": iso(moment + 0.5), "Action": "output", "Package": package, "Output": output})
        stream.append({"Time": iso(moment + 0.6), "Action": terminal, "Package": package, "Elapsed": 0.6})
        write_events(directory / "go-test-events-71" / f"{name}.jsonl", stream)

    def render(label, siblings=(), extra=(), mutate=None):
        """report and check of the run, and the report's phase 3 row (None where report refused)."""
        directory = root / label
        spec = {"run": 9000000090, "jobs": [{"id": 71, "name": "envoy-go-race / envoy-go-race (leg 5)",
                                             "start": start, "seconds": 100, "binaries": [migration, *extra]}]}
        source = directory.with_suffix(".json")
        source.write_text(json.dumps(spec))
        synth([str(directory), str(source), repo])
        for name, package_dir, at, kind in siblings:
            sibling(directory, name, package_dir, at, kind)
        if mutate:
            mutate(directory)
        users = directory / "users.txt"
        users.write_text(store + "\tboth\n")
        common = ["--into", str(directory), "--users", str(users), "--repo", repo]
        reader = [sys.executable, os.environ["DATABASE_COST_READER"]]
        report = subprocess.run([*reader, "report", *common, "--run", "9000000090"],
                                text=True, capture_output=True, check=False)
        doc = directory / "report.md"
        doc.write_text(report.stdout)
        done = subprocess.run([*reader, "check", "--doc", str(doc), *common], text=True, capture_output=True, check=False)
        row = None
        if report.returncode == 0:
            columns, rows = dc.parse_tables(report.stdout)[title]
            row = dict(zip(columns, next(row for row in rows if row[0] == phase3), strict=True))
        return report.returncode, done.returncode, done.stdout + done.stderr, row

    valid = render("valid")
    require(valid[:2] == (0, 0), "a valid migration phase passes the real report and check")
    require("not read" not in valid[3][others], "its other binaries' requests are a read bound")

    nonbinary = [("no-test-files", "packages/envoy/internal/buildversion", 15, "no tests"),
                 ("cached", "packages/envoy/testdbcost", 16, "cached")]
    quiet = render("nonbinary-siblings", nonbinary)
    require(quiet[:2] == (0, 0) and "has no request evidence" not in quiet[2],
            "no-test-files and cached siblings are no request peers and leave check green")
    require(quiet[3] == valid[3], "non-binary siblings change no phase figure")

    ran = render("ran-without-record", [*nonbinary, ("ran-no-record", lister, 17, "ran")])
    require(ran[0] == 0 and ran[1] == 1, "a binary that ran with no row or span file keeps the report readable and fails check")
    require(phase_gap in ran[2] and "ran-no-record.jsonl at" in ran[2] and "has no request evidence" in ran[2],
            "that binary refuses the phase's other-request credit, naming its execution")
    require("ran a test binary and has no row" in ran[2], "... and stays a missing wrapper row")
    require("not read:" in ran[3][others], "the report shows that phase bound as unknown")
    require("no-test-files.jsonl at" not in ran[2] and "cached.jsonl at" not in ran[2],
            "the non-binary siblings stay out of that refusal")

    def drop_span_file(directory):
        package = module_path(repo, lister)
        for path in (directory / "go-test-events-71" / "database-cost").glob("*.jsonl"):
            if json.loads(path.read_text().split("\n", 1)[0])["package"] == package:
                path.unlink()

    lost = render("lost-span-file", nonbinary, [binary(lister, 15, 2, [{"name": "TestLost", "elapsed": 1}])], drop_span_file)
    require(lost[0] == 0 and lost[1] == 1 and phase_gap in lost[2] and "has no request evidence" in lost[2],
            "a binary whose row survived but whose span file was lost still refuses phase credit")
    def lose_peer_identity(directory):
        path = sorted((directory / "go-test-events-71/cpu").glob("*.json"))[1]
        row = json.loads(path.read_text())
        row.pop("postgres")
        path.write_text(json.dumps(row))

    unknown = render("unknown-peer-server", nonbinary, [binary(lister, 15, 2, [{"name": "TestPeer", "elapsed": 1}])], lose_peer_identity)
    require(unknown[1] == 1 and "migrated phase: figure other binaries on the server: not read:" in unknown[2],
            "a peer with an unknown server also refuses the phase overlap count")
    require("not read:" in unknown[3]["other binaries on the server"], "the phase report preserves that overlap-count gap")
    print(f"phase peer controls: {checks} passed")


def enumeration_controls(args):
    """Explicit server bindings and row creation order must not change reader attribution."""
    import copy
    import subprocess
    root, repo = Path(args[0]), args[1]
    root.mkdir(parents=True, exist_ok=True)
    dc, _ = reader_tree(repo)
    package = "packages/envoy/internal/dispatch/store"
    job = "envoy-go-race / envoy-go-race (leg 5)"
    checks = 0

    def require(condition, label):
        nonlocal checks
        if not condition:
            raise AssertionError(label)
        checks += 1
        print("  PASS: enumeration " + label)

    def render(label, target, reverse_creation, explicit=True):
        directory = root / label
        spec = {"run": 9000000093, "jobs": [{"id": 71, "name": job, "start": "2026-12-04T10:00:00Z",
                "seconds": 100, "binaries": [
                    {"package": package, "at": 10, "wall": 10, "server": "aaaaaaaaaaaa",
                     "readings": [[0, 0, 0, 0], [1, 1, 1, 1]], "spans": []},
                    {"package": package, "at": 10, "wall": 30, "server": "aaaaaaaaaaaa",
                     "readings": [[0, 0, 0, 0], [1, 1, 1, 1]],
                     "spans": [{"kind": "create", "at": at, "seconds": seconds,
                                "attrs": {"database": "test", "db": name,
                                          **({"server": "service:aaaaaaaaaaaa"} if explicit else {})}}
                               for name, at, seconds in (("inside", 3, 1), ("straddles", 9, 2), ("outside", 20, 1))]}]}]}
        source = directory.with_suffix(".json")
        source.write_text(json.dumps(spec))
        synth([str(directory), str(source), repo])
        paths = sorted(directory.glob("go-test-events-71/cpu/*.json"))
        if reverse_creation:
            rows = [(path, path.read_bytes()) for path in paths]
            for path, _ in rows:
                path.unlink()
            for path, data in reversed(rows):
                path.write_bytes(data)
        row = json.loads(paths[target].read_text())
        second = copy.deepcopy(row["postgres"][0])
        second.update(var="BROKER_TEST_DATABASE_URL", vars=["BROKER_TEST_DATABASE_URL"], instance_id="bbbbbbbbbbbb")
        for side in ("before", "after"):
            second[side]["instance_id"] = "bbbbbbbbbbbb"
        row["postgres"].append(second)
        paths[target].write_text(json.dumps(row))
        users = directory / "users.txt"
        users.write_text(package + "\tboth\n")
        flags = ["--into", str(directory), "--users", str(users), "--repo", repo]
        reader = [sys.executable, os.environ["DATABASE_COST_READER"]]
        report = subprocess.run([*reader, "report", *flags, "--run", "9000000093"],
                                text=True, capture_output=True, check=False)
        doc = directory / "report.md"
        doc.write_text(report.stdout)
        checked = subprocess.run([*reader, "check", "--doc", str(doc), *flags],
                                 text=True, capture_output=True, check=False)
        columns, rows = dc.parse_tables(report.stdout)["Each binary's servers"]
        return report.returncode, checked.returncode, [dict(zip(columns, row)) for row in rows], paths

    for target in (0, 1):
        first = render(f"server-on-{target}-forward", target, False)
        reverse = render(f"server-on-{target}-reverse", target, True)
        require(first[:2] == reverse[:2] == (0, 0), f"both row creation orders give complete evidence with server Y on binary {target + 1}")
        require(first[2] == reverse[2], "the reader's per-binary/per-server table is independent of row creation order")
        ids = [path.stem for path in first[3]]
        held = {(row["binary"], row["server"].rsplit(" ", 1)[-1]):
                (row["other binaries on it"], row["other binaries' checkpoint requests"]) for row in first[2]}
        expected = {(ids[0], "aaaaaaaaaaaa"): ("1", "2–4 (bound: straddling statements)"),
                    (ids[1], "aaaaaaaaaaaa"): ("1", "0 (exact)"),
                    (ids[target], "bbbbbbbbbbbb"): ("0", "0 (exact)")}
        require(held == expected, "overlap counts and request bounds follow the explicit row/server bindings, not a preferred execution")
    ambiguous = render("unnamed-on-two-services", 1, True, explicit=False)
    require(ambiguous[:2] == (0, 1) and any("not read:" in row["other binaries' checkpoint requests"] for row in ambiguous[2]),
            "unnamed work on two services still refuses attribution rather than choosing the first service")
    print(f"enumeration controls: {checks} passed")


def population_peer_controls(args):
    """Constructed complete populations for synthetic heads, not an R1 snapshot of this checkout."""
    import subprocess
    root, repo = Path(args[0]), args[1]
    root.mkdir(parents=True, exist_ok=True)
    dc, _ = reader_tree(repo)
    store = "packages/envoy/internal/dispatch/store"
    actual_user = "packages/envoy/internal/cipher/store"
    nonuser = "packages/envoy/internal/redact"
    head = "a" * 40
    checks = 0

    def require(condition, label):
        nonlocal checks
        if not condition:
            raise AssertionError(label)
        checks += 1
        print("  PASS: population peers " + label)

    def invoke(command, directory, flags):
        argv = [sys.executable, os.environ["DATABASE_COST_READER"], command, *flags]
        argv += ["--run", "9000000092"] if command == "report" else ["--doc", str(directory / "report.md")]
        result = subprocess.run(argv, text=True, capture_output=True, check=False)
        if command == "report":
            (directory / "report.md").write_text(result.stdout)
        return result.returncode, result.stdout + result.stderr

    def render(label, peer=nonuser, full=True, source_head=head, damage=None, cohort_peer=False):
        directory = root / label
        source = directory.with_suffix(".json")
        main = {"package": store, "at": 10, "wall": 40, "server": "aaaaaaaaaaaa",
                "readings": [[1, 2, 3, 4], [5, 6, 7, 8]],
                "tests": [{"name": "TestA", "at": 2, "elapsed": 20}],
                "spans": [{"kind": "create", "at": 1, "seconds": 1, "test": "TestA",
                           "attrs": {"database": "test", "db": "a"}},
                          {"kind": "migrate", "at": 3, "seconds": 2, "test": "TestA", "attrs": {"db": "a"}},
                          {"kind": "drop", "at": 25, "seconds": 1, "test": "TestA",
                           "attrs": {"database": "test", "db": "a"}}]}
        other = {"package": peer, "at": 15, "wall": 2, "server": "aaaaaaaaaaaa",
                 "readings": [[1, 2, 3, 4], [5, 6, 7, 8]], "tests": [{"name": "TestPeer", "elapsed": 1}]}
        spec = {"run": 9000000092, "head": head, "jobs": [{"id": 71,
                "name": "envoy-go-race / envoy-go-race (leg 5)", "start": "2026-12-04T10:00:00Z",
                "seconds": 100, "binaries": [main, other]}]}
        source.write_text(json.dumps(spec))
        synth([str(directory), str(source), repo])
        # This peer really ran and kept its nonempty wrapper reading, but produced no recorder file.
        for path in (directory / "go-test-events-71/database-cost").glob("*.jsonl"):
            if json.loads(path.read_text().split("\n", 1)[0])["package"] == module_path(repo, peer):
                path.unlink()
        if damage:
            for path in (directory / "go-test-events-71/cpu").glob("*.json"):
                row = json.loads(path.read_text())
                if row["cwd"] == peer:
                    if damage == "row":
                        path.unlink()
                    elif damage == "absolute cwd":
                        row["cwd"] = "/isolated/checkout/" + peer
                        path.write_text(json.dumps(row))
                    else:
                        row.pop("postgres")
                        path.write_text(json.dumps(row))
        users = directory / "users.txt"
        users.write_text(store + "\tboth\n" + (peer + "\tboth\n" if cohort_peer else ""))
        population = directory / "constructed-full-users.txt"
        population.write_text(store + "\tboth\n" + actual_user + "\tboth\n")
        flags = ["--into", str(directory), "--users", str(users), "--repo", repo]
        if full:
            flags += ["--full-users", source_head, str(population)]
        report = invoke("report", directory, flags)
        check = invoke("check", directory, flags)
        tables_ = dc.parse_tables((directory / "report.md").read_text()) if report[0] == 0 else {}
        return directory, flags, report, check, tables_

    def phase(result):
        columns, rows = result[4]["Database cost by package and job"]
        return next(dict(zip(columns, row)) for row in rows if row[0] == "phase 3: the dispatch/store migration tests")

    default = render("no-full-population", full=False)
    require(default[2][0] == 0 and default[3][0] == 1 and "has no request evidence" in default[3][1],
            "absence from a filtered cohort alone never establishes a non-user")
    known = render("known-nonuser")
    require(known[2][0] == known[3][0] == 0, "an explicit complete population admits a known non-user without any open span")
    require(phase(known)["other binaries' checkpoint requests"].rsplit(": ", 1)[-1] == "0 (exact)",
            "the known non-user contributes zero logical requests")
    require(phase(known)["other binaries on the server"] == "1", "that actually-run peer still counts as an overlapping binary")
    columns, rows = known[4]["Each phase's windows and servers"]
    counts = [dict(zip(columns, row))["overlapping binaries"] for row in rows]
    require(counts == ["1"], "phase-server overlap counts use the integer column formatter, not 1.00")
    columns, rows = known[4]["Full database-user populations"]
    record = dict(zip(columns, rows[0]))
    require(record["SHA-256"] == dc.hashlib.sha256((known[0] / "constructed-full-users.txt").read_bytes()).hexdigest()
            and record["stated source head"] == head and record["jobs with matching head metadata"] == "1",
            "the full population records its actual digest and matching head metadata")
    absolute = render("absolute-nonuser-row", damage="absolute cwd")
    require(absolute[3][0] == 0 and phase(absolute)["other binaries on the server"] == "1",
            "absolute wrapper paths reuse the same proven repository mapping")

    wrong_head = render("wrong-full-population-head", source_head="b" * 40)
    require(wrong_head[3][0] == 1 and "has no request evidence" in wrong_head[3][1],
            "a full population stated for another head grants no zero-request inference")
    for label, peer, damage in (("user-lost-span", actual_user, None),
                                ("user-lost-row", actual_user, "row"),
                                ("user-omitted-postgres", actual_user, "postgres"),
                                ("nonuser-lost-row", nonuser, "row"),
                                ("nonuser-omitted-postgres", nonuser, "postgres")):
        result = render(label, peer=peer, damage=damage)
        require(result[2][0] == 0 and result[3][0] == 1 and "not read:" in phase(result)["other binaries' checkpoint requests"],
                label + " remains an unknown request bound and fails check")
    filtered_user = render("filtered-genuine-user", peer=actual_user, full=False)
    require(filtered_user[3][0] == 1, "an omitted genuine user without a full population is not relabelled as a non-user")

    without_full = known[1][:-3]
    status, output = invoke("check", known[0], without_full)
    require(status == 1 and "check was given no --full-users inputs" in output, "check requires the same full-population context")
    population = known[0] / "constructed-full-users.txt"
    population.write_text(population.read_text() + "\n")
    status, output = invoke("check", known[0], known[1])
    require(status == 1 and "SHA-256" in output, "check detects a changed full-population digest")
    omitted = render("contradictory-full-population", peer=nonuser, cohort_peer=True)
    require(omitted[2][0] == 2 and "omits reporting-cohort users" in omitted[2][1],
            "a declared complete population cannot contradict the known reporting cohort")
    print(f"population peer controls: {checks} passed")


def reader_correction_controls(args):
    """Source bindings, physical outcomes and the paired R2 work-selection boundary."""
    import copy
    import subprocess
    root, repo = Path(args[0]), args[1]
    root.mkdir(parents=True, exist_ok=True)
    dc, repository = reader_tree(repo)
    package = "packages/envoy/internal/dispatch/store"
    job = "envoy-go-race / envoy-go-race (leg 5)"
    checks = 0
    base = {"run": 9000000091, "head": "a" * 40, "jobs": [{"id": 71, "name": job,
            "start": "2026-12-04T10:00:00Z", "seconds": 100, "binaries": [{
                "package": package, "at": 10, "wall": 50, "server": "aaaaaaaaaaaa",
                "readings": [[1, 2, 3, 4], [5, 6, 7, 8]], "tests": [{"name": "TestA", "elapsed": 40}],
                "spans": [{"kind": "create", "at": 1, "seconds": 1, "test": "TestA",
                           "attrs": {"database": "test", "db": "a", "statement": "ran", "statements": [{
                               "at": 1.1, "stmt_seconds": 0.1, "created": False, "sqlstate": "55006",
                               "pg_file": "dbcommands.c", "pg_routine": "createdb", "pg_line": 1407}]}}]}]}]}

    def require(condition, label):
        nonlocal checks
        if not condition:
            raise AssertionError(label)
        checks += 1
        print("  PASS: reader corrections " + label)

    def construct(label, spec=None, mutate=None, tree=repo):
        directory = root / label
        directory.parent.mkdir(parents=True, exist_ok=True)
        source = directory.with_suffix(".json")
        source.write_text(json.dumps(spec or base))
        synth([str(directory), str(source), tree])
        users = directory / "users.txt"
        users.write_text(package + "\tboth\n")
        if mutate:
            mutate(directory)
        return directory

    def report_check(directory, tree=repo, extra=(), second=None):
        common = ["--into", str(directory), "--users", str(directory / "users.txt"), "--repo", tree]
        if second:
            common += ["--second", str(second)]
        reader = [sys.executable, os.environ["DATABASE_COST_READER"]]
        report = subprocess.run([*reader, "report", *common, "--run", "9000000091", *extra],
                                text=True, capture_output=True, check=False)
        path = directory / ("paired.md" if extra else "report.md")
        path.write_text(report.stdout)
        checked = subprocess.run([*reader, "check", "--doc", str(path), *common, *extra],
                                 text=True, capture_output=True, check=False)
        return report.returncode, checked.returncode, checked.stdout + checked.stderr, dc.parse_tables(report.stdout)

    def mapped(directory, number=180006):
        for path in (directory / "go-test-events-71/cpu").glob("*.json"):
            row = json.loads(path.read_text())
            row["postgres"][0]["server_version_num"] = number
            for phase in ("before", "after"):
                reading = row["postgres"][0][phase]
                reading.pop("server_version")
                reading["server_version_num"] = number
            path.write_text(json.dumps(row))

    def source_tree(label, transform):
        tree = root / label
        tree.mkdir()
        for name in ("packages", "tools", "scripts"):
            (tree / name).symlink_to(Path(repo) / name, target_is_directory=True)
        (tree / ".github").mkdir()
        for entry in (Path(repo) / ".github").iterdir():
            target = tree / ".github" / entry.name
            if entry.name == "workflows":
                shutil.copytree(entry, target)
            else:
                target.symlink_to(entry, target_is_directory=entry.is_dir())
        workflow = tree / dc.JobPlan(repository, job).workflow
        workflow.write_text(transform(workflow.read_text()))
        return str(tree)

    directory = construct("resolved-image", mutate=mapped)
    result = report_check(directory)
    require(result[:2] == (0, 0), "a real resolved service plan admits a row with no version text or invented image field")
    require(result[3]["Each database statement"][1][0][-1] == "createdb-55006-source-in-use",
            "the mapped-plan refusal retains its exact source site")
    wrong = construct("wrong-number", mutate=lambda d: mapped(d, 180007))
    result = report_check(wrong)
    require(result[1] == 1 and "pre-checkpoint" in result[2], "mapped image plus a mismatched version number remains unknown")

    plan = dc.JobPlan(repository, job)
    image = next(service["image"] for name, service in plan.job["services"].items() if "postgres" in name)
    wrong_image = source_tree("wrong-image-source", lambda text: text.replace(image,
        "ghcr.io/cybermonklabs/legion/ci@sha256:3950ad7c3148ca2175ef1b6c36c9efbf78957ae8fbe8b3a5d7c35af50500382f"))
    ambiguous = source_tree("ambiguous-image-source", lambda text: text.replace("    services:\n",
        "    services:\n      other_postgres:\n        image: " + image + "\n"))
    unpinned = source_tree("unpinned-image-source", lambda text: text.replace(image, "postgres:18"))
    remote = source_tree("remote-service-source", lambda text: text.replace("@localhost:5432/", "@elsewhere:5432/"))
    malformed_source = source_tree("malformed-image-source", lambda text: text.replace("image: " + image, "image: []"))
    for label, tree in (("wrong-image", wrong_image), ("ambiguous-image", ambiguous), ("unpinned-image", unpinned),
                        ("remote-service", remote), ("malformed-image", malformed_source)):
        result = report_check(construct(label, mutate=mapped, tree=tree), tree)
        require(result[1] == 1 and "pre-checkpoint" in result[2], label + " cannot supply a package-source binding")
    bad_site = copy.deepcopy(base)
    bad_site["jobs"][0]["binaries"][0]["spans"][0]["attrs"]["statements"][0]["pg_line"] += 1
    result = report_check(construct("mapped-wrong-site", bad_site, mapped))
    require(result[1] == 1 and "pre-checkpoint" in result[2], "a resolved image never admits an adjacent failure line")
    result = report_check(construct("exact-build-wrong-plan", tree=wrong_image), wrong_image)
    require(result[:2] == (0, 0), "the exact recorded build path remains independent of mapped-plan admission")

    document, model = dc.build_document(dc.parse(["report", "--into", str(directory), "--users", str(directory / "users.txt"),
                                                  "--repo", repo, "--run", "9000000091"]))
    execution = model.run.executions[0]
    builds = copy.deepcopy(dc.PG_SITES["builds"])
    try:
        for build in dc.PG_SITES["builds"]:
            build.pop("server_version_num")
        dc.compute_job_lifetimes([execution])
        require(isinstance(execution.operations[0]["requests"], str), "a source entry missing its version number is not defaulted")
    finally:
        dc.PG_SITES["builds"] = builds

    for kind, count in (("create", "clones from template"), ("drop", "drops on a test's path")):
        malformed = copy.deepcopy(base)
        span = malformed["jobs"][0]["binaries"][0]["spans"][0]
        span["kind"] = kind
        span["attrs"].update(statement="ran", statements=[])
        result = report_check(construct("malformed-" + kind, malformed))
        columns, rows = result[3]["Database cost by package and job"]
        row = next(dict(zip(columns, row)) for row in rows if row[0] == package)
        require(row[count].startswith("not read:"), "malformed ran/empty " + kind + " has an unknown physical count, not zero")
        require(result[1] == 1, "malformed " + kind + " outcomes refuse measurement credit")

    boundary = copy.deepcopy(base)
    boundary["jobs"][0]["binaries"][0]["spans"] = [{"kind": "create", "at": 1, "seconds": 30, "test": "TestA",
                                                  "attrs": {"database": "test", "db": "boundary"}}]

    def legacy_readings(directory):
        for path in (directory / "go-test-events-71/cpu").glob("*.json"):
            row = json.loads(path.read_text())
            row["postgres"][0].update(server_version_num=160002, source="pg_stat_bgwriter")
            for phase in ("before", "after"):
                row["postgres"][0][phase].update(server_version_num=160002, server_version="16.2",
                                                 source="pg_stat_bgwriter", num_done=None)
            path.write_text(json.dumps(row))

    legacy = copy.deepcopy(boundary)
    legacy["jobs"][0]["binaries"][0]["spans"].append({"kind": "migrate", "at": 33, "seconds": 3, "test": "TestA", "attrs": {"db": "boundary"}})
    result = report_check(construct("legacy-phase", legacy, legacy_readings))
    require(result[:2] == (0, 0), "an unavailable legacy num_done does not become a false aggregate phase refusal")

    before, after = [], []
    checkout = Path(repo) / ".github/scripts/testdata/database-cost/main-tip/checkout-600918f7.txt"
    for side, into in (("before", before), ("after", after)):
        for attempt in (1, 2):
            spec = copy.deepcopy(boundary)
            spec.update(attempt=attempt, head=("a" if side == "before" else "b") * 40)
            spec["jobs"][0]["seconds"] = 500 if side == "before" else 470
            path = construct("boundary/" + side + f"/run-{attempt}", spec)
            changes([str(path), "70", str(checkout)])
            into.append(path)

    def selected_cost(result):
        columns, rows = result[3]["Database costs on " + job]
        return next(dict(zip(columns, row))["S6 outcome"] for row in rows if row[1] == "clones")

    no_cut = report_check(before[0], second=before[1])
    paired = ["--cut", "Boundary", package, job, "--before", str(before[0].parent), "--after", str(after[0].parent)]
    complete = report_check(before[0], extra=paired, second=before[1])
    single = ["--cut", "Boundary", package, job, "--before", str(before[0]), "--after", str(after[0])]
    one = report_check(before[0], extra=single, second=before[1])
    require(no_cut[:2] == complete[:2] == one[:2] == (0, 0), "the R2 boundary records have complete source, population and counter evidence")
    require(selected_cost(no_cut) == "take" and selected_cost(complete) == "no cost needed",
            "the last complete 470-second pair changes R2 work selection across 480 seconds")
    require(selected_cost(one) == "take", "one-attempt diagnosis does not replace that paired R2 evidence")

    wrapper_path = Path(repo) / ".github/scripts/go-cpu-exec.py"
    spec = importlib.util.spec_from_file_location("database_cost_wrapper_controls", wrapper_path)
    wrapper = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(wrapper)
    environment = {name.encode(): b"configured" for name in wrapper.PG_VARS}
    for argv, runs in ((["x.test"], True), (["x.test", "-test.list=Test"], False),
                       (["x.test", "--test.list", "Test"], False), (["x"], False), (["x.test", "-test.run=Test"], True)):
        require(wrapper.runs_tests(argv) is runs and wrapper.postgres_names(argv, environment) == (list(wrapper.PG_VARS) if runs else []),
                "wrapper test-run classification preserves " + repr(argv))
    print(f"reader correction controls: {checks} passed")


COMMANDS = {"page": page, "open": open_line, "drop-terminal": drop_terminal, "drop-package": drop_package,
            "drop-test": drop_test, "set-result": set_result, "add-test": add_test, "truncate": truncate,
            "rm-spans": rm_spans, "add-span": add_span, "span-sum": span_sum, "union-migrations": union_migrations,
            "seed-gap": seed_gap, "cell": cell, "set-cell": set_cell, "swap": swap, "keys": keys,
            "seed-tests": seed_tests, "synth": synth, "col": col, "store-run-inside": store_run_inside,
            "add-reading": add_reading, "rows-from": rows_from, "row-with": row_with, "margins": margins,
            "reading-delta": reading_delta, "span-run": span_run, "stock-figures": stock_figures, "drop-job": drop_job,
            "changes": changes, "job-result": job_result, "rerun": rerun, "set-head": set_head,
            "kept-cases": kept_cases, "section": section, "pad-spans": pad_spans, "mark-execution": mark_execution,
            "plant-empty": plant_empty, "restore-variant": restore_variant, "consistent": consistent,
            "retained-controls": retained_controls, "diagnostic-cut-controls": diagnostic_cut_controls,
            "phase-peer-controls": phase_peer_controls, "reader-correction-controls": reader_correction_controls,
            "population-peer-controls": population_peer_controls,
            "enumeration-controls": enumeration_controls,
            "same-tables": same_tables}
COMMANDS[sys.argv[1]](sys.argv[2:])
EOF
# tools.py reads the reader itself only to show a synthetic job's cache restore steps on its jobs page
# (skipped_restores), from the workflow plan at the checkout or tree it is given.
tools() { DATABASE_COST_READER="$reader" DATABASE_COST_REPO="$repo" python3 "$work/tools.py" "$@"; }
consistent_report() { tools consistent "$1" "$code" "$out"; }
run_control_group() {
  local group=$1 directory=$2 status
  if tools "$group" "$directory" "$repo"; then status=0; else status=$?; fi
  check "$group passes" "$(is "$status" 0)"
}
if [ "${1:-}" = --retained-controls ]; then
  tools retained-controls "$work/retained" "$repo"
  tools diagnostic-cut-controls "$work/diagnostic" "$repo"
  tools phase-peer-controls "$work/phase-peers" "$repo"
  tools reader-correction-controls "$work/reader-corrections" "$repo"
  tools population-peer-controls "$work/population-peers" "$repo"
  tools enumeration-controls "$work/enumeration" "$repo"
  exit
fi
if [ "${1:-}" = --diagnostic-cut-controls ]; then
  tools diagnostic-cut-controls "$work/diagnostic" "$repo"
  exit
fi
if [ "${1:-}" = --phase-peer-controls ]; then
  tools phase-peer-controls "$work/phase-peers" "$repo"
  exit
fi
if [ "${1:-}" = --reader-correction-controls ]; then
  tools reader-correction-controls "$work/reader-corrections" "$repo"
  exit
fi
if [ "${1:-}" = --population-peer-controls ]; then
  tools population-peer-controls "$work/population-peers" "$repo"
  exit
fi
if [ "${1:-}" = --enumeration-controls ]; then
  tools enumeration-controls "$work/enumeration" "$repo"
  exit
fi

mkdir -p "$work/bin"
cat >"$work/bin/gh" <<'EOF'
#!/usr/bin/env bash
# A stand-in for gh: answers collect's reads from $GH_FIXTURE, logs each call to $GH_CALLS, and
# refuses every other call with exit 1.
set -euo pipefail
printf '%s\n' "$*" >>"$GH_CALLS"
refuse() {
  echo "stand-in gh: no answer for: $*" >&2
  exit 1
}
if [[ -n ${GH_RATE_LIMIT_ONCE:-} && ! -e $GH_RATE_LIMIT_ONCE && "$*" != *rate_limit* ]]; then
  : >"$GH_RATE_LIMIT_ONCE"
  echo "gh: API rate limit exceeded for installation ID 1. (HTTP 403)" >&2
  exit 1
fi
if [[ ${1:-} == run && ${2:-} == download ]]; then
  [[ $# -eq 9 && $3 =~ ^[0-9]+$ && $4 == -R && $5 == cybermonklabs/legion && $6 == -n && $8 == -D ]] || refuse "$@"
  if [[ -n ${GH_DOWNLOAD_500:-} && $7 == "$GH_DOWNLOAD_500" ]]; then
    echo "error downloading $7: HTTP 500: Failed to generate URL to download artifact (https://api.github.com/repos/cybermonklabs/legion/actions/artifacts/1/zip)" >&2
    exit 1
  fi
  if [[ ! -d $GH_FIXTURE/$7 ]]; then
    echo "no artifact matches any of the names or patterns provided" >&2
    exit 1
  fi
  mkdir -p "$9"
  cp -R "$GH_FIXTURE/$7/." "$9/"
  exit 0
fi
[[ ${1:-} == api ]] || refuse "$@"
escapes=false include=false endpoint=""
for word in "${@:2}"; do
  case "$word" in
    --allow-escape-sequences) escapes=true ;;
    --include) include=true ;;
    -*) refuse "$@" ;;
    *)
      [[ -z $endpoint ]] || refuse "$@"
      endpoint=$word
      ;;
  esac
done
base='^repos/cybermonklabs/legion/actions/'
if [[ $endpoint == rate_limit ]] && $include; then
  printf 'HTTP/2.0 200 OK\r\nx-ratelimit-remaining: 5000\r\nx-ratelimit-reset: %s\r\n\r\n{}\n' "$(($(date +%s) + 2))"
  exit 0
elif [[ $endpoint =~ ${base}runs/([0-9]+)/attempts/([0-9]+)$ ]]; then
  file="$GH_FIXTURE/run.json"
elif [[ $endpoint =~ ${base}runs/([0-9]+)/attempts/([0-9]+)/jobs[?]per_page=100\&page=([0-9]+)$ ]]; then
  file="$GH_FIXTURE/jobs-page-${BASH_REMATCH[3]}.json"
elif [[ $endpoint =~ ${base}jobs/([0-9]+)/logs$ ]]; then
  if ! $escapes; then
    echo "the response contains terminal escape sequences; pass --allow-escape-sequences to output it anyway" >&2
    exit 1
  fi
  file="$GH_FIXTURE/job-${BASH_REMATCH[1]}.log"
else
  refuse "$@"
fi
if [[ ! -f $file ]]; then
  echo "gh: Not Found (HTTP 404)" >&2
  exit 1
fi
cat "$file"
EOF
chmod +x "$work/bin/gh"
export PATH="$work/bin:$PATH" GH_CALLS="$work/gh-calls.log"

# The tree each historical run tested, as testdata/database-cost/ keeps it: the files the reader
# reads there, packed in the run's tree.tar.gz (its README says which, and from which commit) and
# unpacked here. A historical run's report, check, kept and collect read its jobs' plans, steps
# and needs from the workflows of the tree that ran them, so a later change to ci.yaml moves no
# figure of theirs; a synthetic run, which tools.py writes from this checkout, reads this checkout.
tree_a="$work/tree-47304795518" tree_b="$work/tree-47502597145" tree_c="$work/tree-47964434462"
mkdir -p "$tree_a" "$tree_b" "$tree_c"
tar -xzf "$historical/tree.tar.gz" -C "$tree_a"
tar -xzf "$fixtures/run-47502597145/tree.tar.gz" -C "$tree_b"
tar -xzf "$fixtures/b14-exact/tree.tar.gz" -C "$tree_c"
# The coherent run combines those historical jobs with instrumented pod captures. Only its tree
# takes the instrumented plans_test.go that supplies the eight seed rows (the fixture README gives
# its source); the untouched historical run keeps every file from f3f6e061.
coherent_tree="$work/tree-coherent"
cp -R "$tree_a" "$coherent_tree"
cp "$fixtures/plans_test.seed-spans.go.txt" \
  "$coherent_tree/packages/envoy/internal/dispatch/legionfacts/plans_test.go"

# tree_of <run dir>: the repository --repo names for the run <run dir> holds, by its run.json's id.
tree_of() {
  case "$(jq -r .id "$1/run.json")" in
    47304795518)
      if [ -f "$1/coherent-fixture" ]; then echo "$coherent_tree"; else echo "$tree_a"; fi ;;
    47502597145) echo "$tree_b" ;;
    47964434462) echo "$tree_c" ;;
    *) echo "$repo" ;;
  esac
}

# reader <args...>: runs the reader from the repository root; sets out and code.
reader() {
  set +e
  out=$(cd "$repo" && python3 "$reader" "$@" 2>&1)
  code=$?
  set -e
}

# report_of <into> <users> <doc> [args...]: report into the doc, with the run's tree (tree_of) as
# --repo; fails the harness when report fails.
report_of() {
  local into=$1 users=$2 doc=$3
  shift 3
  if ! (cd "$repo" && python3 "$reader" report --into "$into" --users "$users" --run "${REPORT_RUN:-$run}" --repo "$(tree_of "$into")" "$@") >"$doc" 2>"$doc.err"; then
    echo "report failed over $into:" >&2
    cat "$doc.err" >&2
    exit 1
  fi
}

# check_of <doc> <users> <into> [args...]: sets out and code; the run's tree (tree_of) is --repo, and
# the args (a document's --cut, --before and --after) go to check as given.
check_of() { reader check --doc "$1" --users "$2" --into "$3" --repo "$(tree_of "$3")" "${@:4}"; }

# put <into> <job id> <capture dir>: a pod capture as the job's artifact.
put() {
  local dest="$1/go-test-events-$2"
  mkdir -p "$dest"
  cp "$3"/*.jsonl "$dest"/ 2>/dev/null || true
  cp -R "$3/cpu" "$3/database-cost" "$dest"/
}

text_checks=144949691690
memory=144949692324
skips=144949691747
pi=144949690855
race_api3=144949692132
race_api1=144949692043
leg5=144949692270
leg2=144949692014
leg3=144949692005
leg4=144949692203
race5=144949691807
race6=144949691689
daemon2=144949691160
daemon1=144949691239
race_impossible=144949692073
changes=144944968096
tip_a="$fixtures/main-tip/checkout-600918f7.txt"
tip_a_sha=600918f74c58ded2a1a087812bc1ab1ac8c289af
tip_b="$fixtures/main-tip/checkout-other-tip.txt"
tip_b_sha=d1ffe7e4b0a9c8f7e6d5c4b3a2918070f6e5d4c3
envoy=github.com/sjawhar/envoy
daemon=github.com/sjawhar/legion/daemon

# The jobs of the coherent run's jobs page, in its order: a job whose artifact is a pod capture
# keeps only the runner's own steps on the page (:nosteps), as the header says.
coherent_jobs=("$text_checks" "$memory" "$skips" "$pi" "$race_api3:nosteps" "$race_api1:nosteps" "$leg5:nosteps"
  "$leg2:nosteps" "$leg3:nosteps" "$leg4:nosteps" "$race5:nosteps" "$race6:nosteps" "$daemon2:nosteps" "$daemon1:nosteps")

# coherent <dir>: the coherent run of the header.
coherent() {
  local into=$1
  tools page "$into" "$historical" "${coherent_jobs[@]}"
  cp "$historical/run.json" "$into/"
  touch "$into/coherent-fixture"
  cp -R "$historical/go-test-events-$text_checks" "$historical/go-test-events-$memory" "$into/"
  tools open "$into/go-test-events-$text_checks" dispatch-api-source-guards.jsonl "$envoy/internal/dispatch/api" 900001
  tools open "$into/go-test-events-$text_checks" supervise-table.jsonl "$daemon/internal/supervise" 900002
  tools open "$into/go-test-events-$memory" dispatch-memory.jsonl "$envoy/cmd/dispatch" 900003
  local skip_dir="$into/go-test-events-$skips"
  mkdir -p "$skip_dir/cpu"
  cp "$historical/go-test-events-$skips/route-adopter.jsonl" "$skip_dir/"
  cp "$historical/go-test-events-$skips/cpu/1796376981270902925-37387.json" "$skip_dir/cpu/"
  cp -R "$historical/go-test-events-$skips/cpu/runner" "$skip_dir/cpu/"
  cp "$fixtures/pod-b4/backend-count/backend-count-4v5wKK.jsonl" "$skip_dir/"
  cp "$fixtures/pod-b4/backend-count/cpu/"*.json "$skip_dir/cpu/"
  mkdir -p "$skip_dir/database-cost"
  cp "$fixtures/pod-b4/backend-count/database-cost/"*.jsonl "$skip_dir/database-cost/"
  cp -R "$fixtures/pod-b8/go-test-events/controls" "$skip_dir/"
  cp "$fixtures/pod-b8/go-test-events/cpu/"*.json "$skip_dir/cpu/"
  # The skip counter's log: its own job's cache restore, the restore step's group of the log of job
  # 144949691747 (lines 488-515 of log-144949691747.txt, byte for byte), then the pod run's stdout
  # as the job's log of its control cases.
  { sed -n '488,515p' "$historical/log-$skips.txt"; cat "$fixtures/pod-b8/job-log.txt"; } >"$into/job-$skips.log"
  cp -R "$fixtures/pod-b6/go-test-events" "$into/go-test-events-$pi"
  cp -R "$historical/bun-test-reports-$pi" "$into/"
  put "$into" "$race_api3" "$fixtures/pod-b4/api-pause-cont"
  put "$into" "$race_api1" "$fixtures/pod-b4/delivery-history"
  put "$into" "$leg5" "$fixtures/pod-b4/legionfacts"
  put "$into" "$leg2" "$fixtures/pod-b4/cipher-store"
  put "$into" "$leg3" "$fixtures/pod-b4/cipher-storetest-own-servers"
  put "$into" "$leg4" "$fixtures/pod-b4/storetest-past-end"
  put "$into" "$race5" "$fixtures/pod-b4/store"
  put "$into" "$race6" "$fixtures/pod-b4/store-census"
  put "$into" "$daemon2" "$fixtures/pod-b4/daemon-store"
  put "$into" "$daemon1" "$fixtures/pod-b4/launcher-testpg"
  # Each other job the run measures ran its cache restore: its log is that step's group of its own
  # log in run 47304795518 (restore-<id>.txt, as the fixture README cuts it), byte for byte.
  local id
  for id in "$memory" "$pi" "$race_api3" "$race_api1" "$leg5" "$leg2" "$leg3" "$leg4" "$race5" "$race6" "$daemon2" "$daemon1"; do
    cp "$historical/restore-$id.txt" "$into/job-$id.log"
  done
}

cat >"$work/users-coherent.txt" <<'EOF'
packages/daemon/internal/api	deps
packages/daemon/internal/daemon	both
packages/daemon/internal/launcher	deps
packages/daemon/internal/store	both
packages/daemon/internal/supervise	deps
packages/daemon/internal/workflow	both
packages/envoy/cmd/cipher	both
packages/envoy/cmd/dispatch	both
packages/envoy/internal/cipher/api	deps
packages/envoy/internal/cipher/store	both
packages/envoy/internal/cipher/store/storetest	deps
packages/envoy/internal/dispatch/api	both
packages/envoy/internal/dispatch/legionfacts	deps
packages/envoy/internal/dispatch/store	both
packages/envoy/internal/dispatch/store/storetest	both
packages/envoy/internal/textcheck	name
tools/models/internal/runner	name
EOF
users="$work/users-coherent.txt"

coherent "$work/coherent"
doc="$work/coherent.md"
report_of "$work/coherent" "$users" "$doc"

# variant <name>: a copy of the coherent run to change; prints its path.
variant() {
  rm -rf "${work:?}/$1"
  cp -R "$work/coherent" "$work/$1"
  echo "$work/$1"
}

# exits_naming <exit> <description> <regex>...: the reader exited so and its output names each regex.
exits_naming() {
  local want=$1 description=$2 ok=true pattern
  shift 2
  [ "$code" = "$want" ] || ok=false
  for pattern; do
    grep -qE -- "$pattern" <<<"$out" || ok=false
  done
  check "$description" "$ok"
  if [ "$ok" != true ]; then
    printf '    exit %s; output:\n%s\n' "$code" "$(head -n 40 <<<"$out" | sed 's/^/      /')"
  fi
}

# fails_naming <description> <regex>...: check exited 1 and its output names each regex.
fails_naming() { exits_naming 1 "$@"; }

# refuses_naming <description> <regex>...: the reader exited 2, an input it cannot read whole, and
# its output names each regex.
refuses_naming() { exits_naming 2 "$@"; }

# only_failures <regex>...: true/false for check: check named at least one failure, and each line
# naming a failure (each `check: ` line but its count) matches one of the extended regexes.
only_failures() {
  local failure pattern matched any=false
  while IFS= read -r failure; do
    [[ $failure == "check: "* && ! $failure =~ ^check:\ [0-9]+\ failures$ ]] || continue
    # Known incomplete historical records remain failures. These assertions isolate an added
    # mismatch without pretending the original capture supplied its missing measurements.
    if grep -qxF -- "$failure" <<<"${baseline_failures:-}"; then continue; fi
    any=true matched=false
    for pattern; do
      if grep -qE -- "$pattern" <<<"$failure"; then matched=true; break; fi
    done
    $matched || { echo false; return; }
  done <<<"$out"
  $any && echo true || echo false
}

if [ "${1:-}" = --historical-reader-controls ]; then
  echo "Historical reader controls: the three external failures, using only retained input data"
  into=$(variant historical-m5au)
  historical_jobs=()
  for spec in "${coherent_jobs[@]}"; do
    if [ "$spec" = "$race_api3:nosteps" ]; then historical_jobs+=("$race_api3"); else historical_jobs+=("$spec"); fi
  done
  tools page "$into" "$historical" "${historical_jobs[@]}"
  rm -r "$into/go-test-events-$race_api3"
  report_of "$into" "$users" "$work/historical-m5au.md"
  check_of "$work/historical-m5au.md" "$users" "$into"
  check "M5au's check and recorded Lacks agree exactly" "$(consistent_report "$work/historical-m5au.md")"
  fails_naming "M5au retains the actual leg-3 job, step and missing reading" \
    'envoy-go-race-api / envoy-go-race-api \(leg 3\): .*Race-test the Dispatch API.*missing reading'
  check "M5au's compound BRE matcher and exact Lacks comparison both succeed" \
    "$(is "$code|$(contains "$out" 'envoy-go-race-api / envoy-go-race-api (leg 3): .*Race-test the Dispatch API.*missing reading')|$(consistent_report "$work/historical-m5au.md")" "1|true|true")"
  check "M5au's job/step matcher does not accept a different leg" \
    "$(is "$(contains "$out" 'envoy-go-race-api / envoy-go-race-api (leg 2): .*Race-test the Dispatch API.*missing reading')" false)"
  fails_naming "M5au retains the absent required phase and historical counter/request gaps" \
    '^check: API race leg 3 parallel phase: not read: no applicable execution recorded$' \
    'daemon-go / daemon-go \(leg 1\): .*figure counter read windows: .*no actual counter read_start/read_end' \
    'envoy-go / envoy-go \(leg 3\): .*figure checkpoints requested: .*no established own-server read window'

  b9="$fixtures/run-47502597145"
  mkdir -p "$work/historical-m5ak"
  tar -xzf "$b9/attempts.tar.gz" -C "$work/historical-m5ak"
  one="$work/historical-m5ak/attempt-1" two="$work/historical-m5ak/attempt-2"
  REPORT_RUN=47502597145 report_of "$two" "$b9/users.txt" "$work/historical-m5ak.md" --second "$one" \
    --dispositions "$b9/dispositions.tsv" --detail "$work/historical-m5ak-detail.txt"
  tools section "$work/historical-m5ak.md" "Suites over 8 minutes and each cost on them" >"$work/historical-m5ak-suites.md"
  check "M5ak retains every golden table cell, key, column and row order" \
    "$(tools same-tables "$fixtures/golden/database-cost-m5ak.md" "$work/historical-m5ak-suites.md")"
  reader check --doc "$work/historical-m5ak.md" --detail "$work/historical-m5ak-detail.txt" --users "$b9/users.txt" \
    --into "$two" --repo "$tree_b" --second "$one"
  check "M5ak's check and recorded Lacks agree exactly" "$(consistent_report "$work/historical-m5ak.md")"
  fails_naming "M5ak retains missing jobs, cache restores, actual windows, physical outcomes and lifetimes" \
    'daemon-go / daemon-go \(leg 2\): .*a missing reading' \
    'daemon-go / daemon-go-race \(leg 3\): the cache restore of step .*: not read' \
    'daemon-go / daemon-go-race \(leg 3\): .*figure counter read windows: .*no actual counter read_start/read_end' \
    'envoy-go-race / envoy-go-race \(leg 4\): .*figure clones from empty: not read: no create outcome' \
    'envoy-go-race / envoy-go-race \(leg 4\): .*figure checkpoints requested: .*successful drop has no established lifetime or absent name'
  summary "historical database cost reader controls (pure data)"
  exit
fi

echo "M5a: historical diagnostic reports retain source, population and method evidence"
check "the method names the run, attempt and event" \
  "$(contains "$(cat "$doc")" '^| run | 47304795518 |$')"
check "... the attempt" "$(contains "$(cat "$doc")" '^| attempt | 1 |$')"
check "... the event" "$(contains "$(cat "$doc")" '^| event | merge_group |$')"
check "... the head" "$(contains "$(cat "$doc")" '^| head SHA | f3f6e061f920ef824361ed5f8a89dcd0a8d0f435 |$')"
check "... the commit the skip counter checked out, from its log" \
  "$(contains "$(cat "$doc")" '^| envoy-go / envoy-go (skip counter) | ')"
check "... the sources" "$(contains "$(cat "$doc")" 'Sources: the go test events')"
check "... what counts as a clone, a seed and a migration" \
  "$(contains "$(cat "$doc")" 'A clone is a create')"
check "... daemon-go's fuzz iterations, from its workflow for the run's event: a merge group's empty value, unset" \
  "$(contains "$(tools cell "$doc" "The workload each job's workflow gives it" value "daemon-go / daemon-go (leg 2)" LEGION_RUN_FUZZ_ITERS)" '^unset:')"
check "... the users file's SHA-256, that of the bytes it was given, and no head, since none was stated" \
  "$(is "$(tools cell "$doc" "The run" value "users SHA-256")|$(contains "$(tools cell "$doc" "The run" value "users made at")" '^not read:')" \
    "$(sha256sum "$users" | cut -c1-64)|true")"
check "... the skip counter's cache restore, a hit on a fallback key, from its log's restore group, and text-checks', which has no restore step, both required" \
  "$(is "$(tools cell "$doc" "Cache restores of the run's jobs" outcome "envoy-go / envoy-go (skip counter)" \
    actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9)|$(tools cell "$doc" "Cache restores of the run's jobs" outcome "text-checks / text-checks" none)|$(tools col "$doc" "Cache restores of the run's jobs" required | sort -u)" \
    "hit on a fallback key: go-envoy-test-Linux-ARM64-go1.27.3-79fa3b94d1a56355b5eb219da880b242b71dfe78|no restore step|yes")"
check "... and each job the run measures, the pod captures' among them, has its restores read from its log: none is not read" \
  "$(is "$(tools col "$doc" "Cache restores of the run's jobs" outcome | grep -c '^not read' || true)|$(tools cell "$doc" "Cache restores of the run's jobs" outcome "envoy-go / envoy-go (leg 5)" actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9)" \
    "0|hit on a fallback key: go-envoy-test-Linux-ARM64-go1.27.3-79fa3b94d1a56355b5eb219da880b242b71dfe78")"
check "... and the build-tagged user packages/envoy/infra/core with its tag, job and reason" \
  "$(contains "$(cat "$doc")" 'packages/envoy/infra/core, whose dispatch_permissions_live_test.go is tagged natslive and runs in envoy-infra-go')"

echo "the coherent historical run: readable, self-consistent, and incomplete without actual read windows"
check_of "$doc" "$users" "$work/coherent"
check "check refuses the historical report's missing windows rather than grant measurement credit" \
  "$(is "$code|$(contains "$out" 'no actual counter read_start/read_end')" "1|true")"
baseline_failures=$out

echo "the detail file: report --detail moves the listings out, and check --detail reads both"
report_of "$work/coherent" "$users" "$work/split.md" --detail "$work/split-detail.txt"
# shellcheck disable=SC2016 # the backticks are the document's own text, not a substitution
check "the document names the detail file in place of the binaries' table" \
  "$(contains "$(cat "$work/split.md")" '^The table "Each binary" is in `split-detail.txt`, beside this document\.$')"
check "... and holds no listing of each binary" \
  "$(is "$(grep -c '^### Each binary$' "$work/split.md")" 0)"
check "the detail file holds that listing" \
  "$(is "$(grep -c '^### Each binary$' "$work/split-detail.txt")" 1)"
reader check --doc "$work/split.md" --users "$users" --into "$work/coherent" --repo "$coherent_tree" --detail "$work/split-detail.txt"
check "check --detail retains the same incomplete diagnostic status" "$(consistent_report "$work/split.md")"
check_of "$work/split.md" "$users" "$work/coherent"
fails_naming "check of the document alone names a table it lacks" 'the document has no table "Each binary"'

echo "M5b: check with a user that no artifact ran names it and exits 1"
cp "$users" "$work/users-plus.txt"
printf 'packages/daemon/cmd/legion\tboth\n' >>"$work/users-plus.txt"
check_of "$doc" "$work/users-plus.txt" "$work/coherent"
fails_naming "check names packages/daemon/cmd/legion as having no row and no job that ran it" \
  'package packages/daemon/cmd/legion of .* has no row in the table' 'package packages/daemon/cmd/legion of .*: no job read ran it'

echo "M5ay: users.txt carries each package's rule: a line with no rule, or another rule, makes report exit 2 naming the line; check holds the file to the SHA-256 and the stated head the document names"
printf 'packages/envoy/internal/dispatch/store\tboth\npackages/envoy/internal/dispatch/api\n' >"$work/users-norule.txt"
printf 'packages/envoy/internal/dispatch/store\tdeps,name\n' >"$work/users-badrule.txt"
for bad in norule:2:packages/envoy/internal/dispatch/api badrule:1:deps,name; do
  IFS=: read -r name line text <<<"$bad"
  reader report --into "$work/coherent" --users "$work/users-$name.txt" --run "$run" --repo "$coherent_tree"
  refuses_naming "report refuses the $name file as an input it cannot read, naming the file, the line and its text" \
    "users-$name\.txt" "line $line\b" "$text"
done
# The same packages and rules in other bytes: one more blank line at the end.
cp "$users" "$work/users-bytes.txt"
printf '\n' >>"$work/users-bytes.txt"
check_of "$doc" "$work/users-bytes.txt" "$work/coherent"
check "check of the coherent report with a users file of other bytes fails on the users SHA-256 alone, both digests named" \
  "$(is "$code|$(only_failures 'row users SHA-256: ')|$(contains "$out" "$(sha256sum "$work/users-bytes.txt" | cut -c1-64)")" "1|true|true")"
users_head=$(jq -r .head_sha "$historical/run.json")
report_of "$work/coherent" "$users" "$work/m5ay-head.md" --users-head "$users_head"
check "with --users-head, the document names that head as the operator's statement, which the reader does not verify, and without it as not read" \
  "$(is "$(contains "$(tools cell "$work/m5ay-head.md" "The run" value "users made at")" "^stated, not verified: .*$users_head\$")|$(contains "$(tools cell "$doc" "The run" value "users made at")" '^not read:')" \
    "true|true")"
check_of "$work/m5ay-head.md" "$users" "$work/coherent" --users-head "$users_head"
check "... which check holds to the same flag without adding a mismatch" "$(consistent_report "$work/m5ay-head.md")"
check_of "$work/m5ay-head.md" "$users" "$work/coherent"
check "... and fails without it, on that row alone" "$(is "$code|$(only_failures 'row users made at: ')" "1|true")"
reader report --into "$work/coherent" --users "$users" --run "$run" --repo "$coherent_tree" --users-head HEAD
refuses_naming "a --users-head that is no commit is a usage error" "--users-head" "'HEAD'"

# ------------------------------------------------------------------------- the event join

# historical_job <dir> <job id>[:nosteps]: a run of that one job of run 47304795518, with its
# own artifact, and its log where the fixtures keep it: whole (log-<id>.txt), or its cache restore
# step's group (restore-<id>.txt).
historical_job() {
  local into=$1 spec=$2 id=${2%%:*}
  tools page "$into" "$historical" "$spec"
  cp "$historical/run.json" "$into/"
  cp -R "$historical/go-test-events-$id" "$into/"
  if [ -f "$historical/log-$id.txt" ]; then
    cp "$historical/log-$id.txt" "$into/job-$id.log"
  elif [ -f "$historical/restore-$id.txt" ]; then
    cp "$historical/restore-$id.txt" "$into/job-$id.log"
  fi
}

facts="$envoy/internal/dispatch/legionfacts"
facts_row=1796376929298862481-5599
echo "M5n: the join over the real envoy-go (leg 5) artifact, where legionfacts's start comes before its row and its pass after"
historical_job "$work/hist5" "$leg5"
read -r before_ms after_ms <<<"$(tools margins "$work/hist5/go-test-events-$leg5/database-skips-bEb0FJ.jsonl" "$facts" \
  "$work/hist5/go-test-events-$leg5/cpu/$facts_row.json")"
check "the fixture's start event comes 36.6 ms before the row and its pass 1.8 ms after its end" \
  "$(is "$before_ms $after_ms" "36.6 1.8")"
printf 'packages/envoy/internal/dispatch/legionfacts\tdeps\n' >"$work/users-facts.txt"
report_of "$work/hist5" "$work/users-facts.txt" "$work/hist5.md"
check "the row and its events are one execution, the binary named by the row's id" \
  "$(is "$(tools col "$work/hist5.md" "Each binary" binary package packages/envoy/internal/dispatch/legionfacts)" "$facts_row")"
elapsed=$(jq -r --arg p "$facts" 'select(.Package == $p and .Test == null and .Action == "pass") | .Elapsed' \
  "$work/hist5/go-test-events-$leg5/database-skips-bEb0FJ.jsonl")
check "its elapsed is its pass event's, $elapsed s" \
  "$(is "$(tools col "$work/hist5.md" "Each binary" "elapsed s" package packages/envoy/internal/dispatch/legionfacts)" "$(printf '%.2f' "$elapsed")")"
passed=$(jq -s --arg p "$facts" '[.[] | select(.Package == $p and .Test != null and (.Test | contains("/") | not) and .Action == "pass")] | length' \
  "$work/hist5/go-test-events-$leg5/database-skips-bEb0FJ.jsonl")
check "its tests are the execution's: $passed passed" \
  "$(is "$(tools col "$work/hist5.md" "Each binary" "tests passed" package packages/envoy/internal/dispatch/legionfacts)" "$passed")"
check_of "$work/hist5.md" "$work/users-facts.txt" "$work/hist5"
check "check names no binary with no end over the whole stream" "$(lacks "$out" 'no end')"

echo "M5c: the same stream with its terminal event deleted fails check as a binary with no end"
tools drop-terminal "$work/hist5/go-test-events-$leg5/database-skips-bEb0FJ.jsonl" "$facts"
check_of "$work/hist5.md" "$work/users-facts.txt" "$work/hist5"
fails_naming "check names legionfacts in database-skips-bEb0FJ.jsonl as a binary with no end" \
  "envoy-go \(leg 5\): $facts in database-skips-bEb0FJ.jsonl: a binary with no end"

echo "M5d: a measured figure set to 0 fails check"
cp "$doc" "$work/m5d.md"
tools set-cell "$work/m5d.md" "Database cost by package and job" "migration s" 0 packages/envoy/internal/dispatch/store envoy-go-race
check_of "$work/m5d.md" "$users" "$work/coherent"
fails_naming "check names the store row's migration seconds" \
  "row packages/envoy/internal/dispatch/store / envoy-go-race: migration s is '0' in the document"

echo "M5f: a truncated event file fails check"
into=$(variant m5f)
tools truncate "$into/go-test-events-$text_checks/supervise-table.jsonl"
check_of "$doc" "$users" "$into"
fails_naming "check names supervise-table.jsonl as a truncated event file" \
  'text-checks / text-checks: supervise-table.jsonl ends inside a line: a truncated event file'

echo "M5h: a URL-only package in a job with no server: 0 and observed, no server"
check "internal/textcheck in text-checks shows observed, no server" \
  "$(is "$(tools cell "$doc" "Database cost by package and job" servers packages/envoy/internal/textcheck text-checks)" "observed, no server")"
check "... 0 clones" "$(is "$(tools cell "$doc" "Database cost by package and job" "clones from template" packages/envoy/internal/textcheck text-checks)" 0)"
check "... and 0 checkpoints of a server" \
  "$(is "$(tools cell "$doc" "Database cost by package and job" "server num_requested delta" packages/envoy/internal/textcheck text-checks)" 0)"

echo "M5w: race-impossible runs internal/dispatch/api twice; with the second run's row alone removed, check names it"
historical_job "$work/hist-ri" "$race_impossible:nosteps"
printf 'packages/envoy/internal/dispatch/api\tboth\n' >"$work/users-api.txt"
report_of "$work/hist-ri" "$work/users-api.txt" "$work/hist-ri.md"
check "both runs are executions of their own" \
  "$(is "$(tools col "$work/hist-ri.md" "Each binary" binary | tr '\n' ' ')" "1796376871482979945-4670 1796376955186186437-9706 ")"
check_of "$work/hist-ri.md" "$work/users-api.txt" "$work/hist-ri"
check "with both rows, check names no execution with no row" "$(lacks "$out" 'has no row')"
rm "$work/hist-ri/go-test-events-$race_impossible/cpu/1796376955186186437-9706.json"
check_of "$work/hist-ri.md" "$work/users-api.txt" "$work/hist-ri"
fails_naming "check names the second run, race-impossible-internal-dispatch-api-pg-stat.jsonl, as an execution with no row" \
  "$envoy/internal/dispatch/api in race-impossible-internal-dispatch-api-pg-stat.jsonl ran a test binary and has no row"

echo "M5z: text-checks with dispatch-api-source-guards.jsonl alone removed fails check, naming the job and internal/dispatch/api"
into=$(variant m5z)
rm "$into/go-test-events-$text_checks/dispatch-api-source-guards.jsonl"
check_of "$doc" "$users" "$into"
fails_naming "check names text-checks and ./internal/dispatch/api/, though the package has rows from other jobs" \
  'text-checks / text-checks: step .* runs gotestsum dispatch-api-source-guards.jsonl of \./internal/dispatch/api/? and the artifact holds no dispatch-api-source-guards.jsonl'
check "... and the package's row of envoy-go-race-api stays" \
  "$(contains "$(tools keys "$doc" "Database cost by package and job" 2)" '^packages/envoy/internal/dispatch/api / envoy-go-race-api$')"

echo "M5au: a job that ran a step that runs a package of users.txt, and whose whole artifact is gone, is a missing reading, which another job's run of the package does not stand in for"
into=$(variant m5au)
# The jobs page with envoy-go-race-api (leg 3)'s steps as the run gave them, its artifact taken away.
m5au_jobs=()
for spec in "${coherent_jobs[@]}"; do
  if [ "$spec" = "$race_api3:nosteps" ]; then m5au_jobs+=("$race_api3"); else m5au_jobs+=("$spec"); fi
done
tools page "$into" "$historical" "${m5au_jobs[@]}"
rm -r "$into/go-test-events-$race_api3"
report_of "$into" "$users" "$work/m5au.md"
check "internal/dispatch/api still has a row of envoy-go-race-api, from leg 1" \
  "$(contains "$(tools keys "$work/m5au.md" "Database cost by package and job" 2)" '^packages/envoy/internal/dispatch/api / envoy-go-race-api$')"
check_of "$work/m5au.md" "$users" "$into"
check "... and check names leg 3 and its step as a missing reading, with exactly the report's recorded gaps" \
  "$(is "$code|$(contains "$out" 'envoy-go-race-api / envoy-go-race-api (leg 3): .*Race-test the Dispatch API.*missing reading')|$(consistent_report "$work/m5au.md")" "1|true|true")"
fails_naming "historical M5au evidence still names missing counter windows and unknown own-server requests" \
  'daemon-go / daemon-go \(leg 1\): .*figure counter read windows: .*no actual counter read_start/read_end' \
  'envoy-go / envoy-go \(leg 3\): .*figure checkpoints requested: .*no established own-server read window'

echo "M5av: with one of the two event files of internal/dispatch/api in envoy-go (race-impossible) gone, check names the file and the package, and a cut over that job refuses to measure"
# Two sides, each the job's run and its whole re-run, of the historical race-impossible job with its
# steps, a changes job's log for the main tip, and, for the step's files of internal/bus and
# internal/dispatch/docs that the fixture's cut dropped, an execution each that found no test file
# (plant-empty), so that its step's files are all there. The package's rule is name, as the
# historical artifact predates the spans.
printf 'packages/envoy/internal/dispatch/api\tname\n' >"$work/users-api-name.txt"
ri_job="envoy-go / envoy-go (race-impossible)"
for side in before after; do
  into="$work/m5av/$side/run-1"
  historical_job "$into" "$race_impossible"
  ri_dir="$into/go-test-events-$race_impossible"
  ri_start=$(jq -r 'select(.Action == "start" and .Test == null) | .Time' "$ri_dir/race-impossible-internal-dispatch-api.jsonl" | sed -n 1p)
  tools plant-empty "$ri_dir/race-impossible-internal-bus.jsonl" "$envoy/internal/bus" "$ri_start"
  tools plant-empty "$ri_dir/race-impossible-internal-dispatch-docs.jsonl" "$envoy/internal/dispatch/docs" "$ri_start"
  tools changes "$into" 90 "$tip_a"
  tools rerun "$into" "$work/m5av/$side/run-2"
done
m5av_cut=(--cut V packages/envoy/internal/dispatch/api "$ri_job" --before "$work/m5av/before" --after "$work/m5av/after")
reader report --into "$work/m5av/before/run-1" --users "$work/users-api-name.txt" --run "$run" --repo "$tree_a" "${m5av_cut[@]}"
refuses_naming "historical B15 remains incomplete, even when all its event files exist" 'cut V:' 'row written before the checkpoint reader'
rm "$work/m5av/after/run-2/go-test-events-$race_impossible/race-impossible-internal-dispatch-api-pg-stat.jsonl"
report_of "$work/m5av/after/run-2" "$work/users-api-name.txt" "$work/m5av-run.md"
check_of "$work/m5av-run.md" "$work/users-api-name.txt" "$work/m5av/after/run-2"
check "check of that run fails, one lack naming both the file and the package, though the package's other run is there" \
  "$(is "$code|$(grep -F 'race-impossible-internal-dispatch-api-pg-stat.jsonl' <<<"$out" | grep -cF './internal/dispatch/api' || true)" "1|1")"

echo "M5aa: a daemon-go execution of internal/blockers with only its span file removed fails check; one whose file holds only its open line passes with 0 clones"
historical_job "$work/hist-d2" "$daemon2:nosteps"
tools open "$work/hist-d2/go-test-events-$daemon2" daemon-unit.jsonl "$daemon/internal/blockers" 900011
tools open "$work/hist-d2/go-test-events-$daemon2" daemon-unit.jsonl "$daemon/internal/store" 900012
printf 'packages/daemon/internal/blockers\tdeps\npackages/daemon/internal/store\tboth\n' >"$work/users-d2.txt"
report_of "$work/hist-d2" "$work/users-d2.txt" "$work/hist-d2.md"
check_of "$work/hist-d2.md" "$work/users-d2.txt" "$work/hist-d2"
check "with each package's open line, the historical report is self-consistent but still incomplete" "$(consistent_report "$work/hist-d2.md")"
check "... and blockers shows 0 clones" \
  "$(is "$(tools cell "$work/hist-d2.md" "Database cost by package and job" "clones from template" packages/daemon/internal/blockers daemon-go)" 0)"
rm "$work/hist-d2/go-test-events-$daemon2/database-cost/none-900011.jsonl"
check_of "$work/hist-d2.md" "$work/users-d2.txt" "$work/hist-d2"
fails_naming "with blockers' file removed, check names it as a deps-rule execution with no span file" \
  'daemon-go / daemon-go \(leg 2\): packages/daemon/internal/blockers .*an execution of a deps-rule package with no span file'

# ---------------------------------------------------------------------------- the figures

echo "M5e: shared checkpoints, and the lifetimes of databases dropped twice, made again, renamed and dropped by another binary"
cat >"$work/m5e.json" <<'EOF'
{"run": 9000000001, "jobs": [{"id": 31, "name": "envoy-go-race / envoy-go-race (leg 5)", "start": "2026-12-04T10:00:00Z", "seconds": 200,
  "binaries": [
   {"package": "packages/envoy/internal/dispatch/store", "at": 10, "wall": 20, "server": "aaaaaaaaaaaa",
    "readings": [[10, 10, 0, 0], [11, 11, 5, 1]], "tests": [{"name": "TestA", "elapsed": 15}],
    "spans": [{"kind": "create", "key": "store.migratedTemplate", "at": 0.5, "seconds": 0.2,
               "attrs": {"database": "template", "from": "empty", "db": "tmpl"}},
              {"kind": "create", "key": "testdb.DatabaseOn", "test": "TestA", "at": 1, "seconds": 0.1,
               "attrs": {"database": "test", "from": "template", "db": "db1"}},
              {"kind": "drop", "key": "store.dropRoleAfterTestDatabase", "test": "TestA", "at": 5, "seconds": 0.05,
               "attrs": {"database": "test", "db": "db1"}},
              {"kind": "drop", "key": "testdb.DatabaseOn", "test": "TestA", "at": 6, "seconds": 0.04,
               "attrs": {"database": "test", "db": "db1"}}]},
   {"package": "packages/envoy/internal/dispatch/store", "at": 20, "wall": 20, "server": "aaaaaaaaaaaa",
    "readings": [[10, 10, 0, 0], [11, 11, 5, 1]], "tests": [{"name": "TestB", "elapsed": 15}],
    "spans": [{"kind": "create", "key": "store.emptyStore", "test": "TestB", "at": 1, "seconds": 0.1, "attrs": {"database": "test", "from": "empty", "db": "db2"}},
              {"kind": "drop", "key": "store.migrateThrough", "test": "TestB", "at": 2, "seconds": 0.1, "attrs": {"database": "test", "db": "db2"}},
              {"kind": "create", "key": "store.migrateThrough", "test": "TestB", "at": 3, "seconds": 0.1, "attrs": {"database": "test", "from": "template", "db": "db2"}},
              {"kind": "drop", "key": "store.emptyStore", "test": "TestB", "at": 4, "seconds": 0.1, "attrs": {"database": "test", "db": "db2"}}]},
   {"package": "packages/envoy/internal/dispatch/store", "at": 50, "wall": 10, "server": "aaaaaaaaaaaa",
    "readings": [[11, 11, 5, 1], [11, 11, 5, 1]], "tests": [{"name": "TestC", "elapsed": 5}],
    "spans": [{"kind": "create", "key": "cipher.storetest.template", "at": 1, "seconds": 0.2, "attrs": {"database": "template", "from": "empty", "db": "build3"}},
              {"kind": "rename", "key": "cipher.storetest.rename", "at": 2, "seconds": 0.01, "attrs": {"old_db": "build3", "new_db": "final3"}},
              {"kind": "drop", "key": "login_test", "test": "TestC", "at": 3, "seconds": 0.05, "attrs": {"database": "template", "db": "final3"}}]},
   {"package": "packages/envoy/internal/dispatch/store", "at": 70, "wall": 5, "server": "aaaaaaaaaaaa",
    "readings": [[11, 11, 5, 1], [11, 11, 5, 1]], "tests": [{"name": "TestD", "elapsed": 1}],
    "spans": [{"kind": "drop", "key": "store.TestMain", "at": 1, "seconds": 0.05, "attrs": {"database": "template", "db": "tmpl"}}]}]}]}
EOF
tools synth "$work/m5e" "$work/m5e.json" "$repo"
printf 'packages/envoy/internal/dispatch/store\tboth\n' >"$work/users-store.txt"
REPORT_RUN=9000000001 report_of "$work/m5e" "$work/users-store.txt" "$work/m5e.md"
check "checkpoints requested by binary: 5 (a database dropped by dropRoleAfterTestDatabase then by DatabaseOn's drop if exists counts one), 6 (create, drop, create, drop counts two), 3 (create, rename and drop counts one), 1 (a template made in one binary and dropped in another counts one)" \
  "$(is "$(tools col "$work/m5e.md" "Each binary" "checkpoints requested" | tr '\n' ' ')" "5 6 3 1 ")"
check "the first binary keeps both drop timings" \
  "$(is "$(tools col "$work/m5e.md" "Each binary" "drops on a test's path" | sed -n 1p) $(tools col "$work/m5e.md" "Each binary" "drop s" | sed -n 1p)" "2 0.09")"
check "the two binaries that overlap on one server each show the shared checkpoint" \
  "$(is "$(tools col "$work/m5e.md" "Each binary" "server num_done delta" | tr '\n' ' ')" "1 1 0 0 ")"
check "... and each counts the other on the server" \
  "$(is "$(tools col "$work/m5e.md" "Each binary" "other binaries on the server" | tr '\n' ' ')" "1 1 0 0 ")"
check "the total sums checkpoints requested, 15" \
  "$(is "$(tools cell "$work/m5e.md" "Database cost by package and job" "checkpoints requested" total)" 15)"
check "... and not the servers' deltas" \
  "$(is "$(tools cell "$work/m5e.md" "Database cost by package and job" "server num_done delta" total)" "not summed")"

echo "M5i: a seed span inside a template's migrate span counts once, in seeds, and a store run inside a helper's migrate span counts once"
cat >"$work/m5i.json" <<'EOF'
{"run": 9000000002, "jobs": [{"id": 41, "name": "envoy-go-race / envoy-go-race (leg 5)", "start": "2026-12-04T10:00:00Z", "seconds": 100,
  "binaries": [{"package": "packages/envoy/internal/dispatch/store", "at": 10, "wall": 20, "server": "bbbbbbbbbbbb",
    "readings": [[0, 0, 0, 0], [2, 2, 0, 0]], "tests": [{"name": "TestE", "elapsed": 10}],
    "spans": [{"kind": "create", "key": "storetest.makeTemplate", "at": 1, "seconds": 2.0, "attrs": {"database": "template", "from": "empty", "db": "tmpl2"}},
              {"kind": "migrate", "key": "storetest.migrateWithThisTree", "at": 1.1, "seconds": 1.8, "attrs": {"db": "tmpl2"}},
              {"kind": "seed", "key": "legiontest.Write", "at": 1.5, "seconds": 0.5, "attrs": {"db": "tmpl2"}},
              {"kind": "migrate", "key": "store", "at": 2.2, "seconds": 0.3, "attrs": {"db": "tmpl2", "source": "store", "version": 1, "name": "x"}}]}]}]}
EOF
tools synth "$work/m5i" "$work/m5i.json" "$repo"
REPORT_RUN=9000000002 report_of "$work/m5i" "$work/users-store.txt" "$work/m5i.md"
row=(packages/envoy/internal/dispatch/store envoy-go-race)
check "seed s 0.50, migration s 1.30 (the helper's 1.80 less the seed, the store run inside it once), template s 0.20" \
  "$(is "$(tools cell "$work/m5i.md" "Database cost by package and job" "seed s" "${row[@]}") $(tools cell "$work/m5i.md" "Database cost by package and job" "migration s" "${row[@]}") $(tools cell "$work/m5i.md" "Database cost by package and job" "template s" "${row[@]}")" "0.50 1.30 0.20")"

echo "M5ac: an OpenFrom callback's prepare span is template time; a store run added inside it moves to migrations, each second once"
# M3a's own OpenFrom span file is not among the fixtures: the capture of storetest-past-end holds
# a prepare span of the same shape, whose callback took no measurable time, so the 200 ms callback
# of M3a is written here in that shape.
printf 'packages/envoy/internal/dispatch/store/storetest\tboth\n' >"$work/users-synth-ac.txt"
past_dir="$work/coherent/go-test-events-$leg4"
storetest_row=(packages/envoy/internal/dispatch/store/storetest envoy-go)
check "the pod capture's prepare span is in its template seconds and no migration second" \
  "$(is "$(jq -s '[.[] | select(.kind == "prepare" and .attrs.database == "template")] | length' "$past_dir/database-cost/1796436113121065964-33253-33266.jsonl") $(tools cell "$doc" "Database cost by package and job" "migration s" "${storetest_row[@]}")" "1 0.00")"
cat >"$work/m5ac.json" <<'EOF'
{"run": 9000000006, "jobs": [{"id": 45, "name": "envoy-go / envoy-go (leg 4)", "start": "2026-12-04T10:00:00Z", "seconds": 100,
  "binaries": [{"package": "packages/envoy/internal/dispatch/store/storetest", "at": 10, "wall": 20, "server": "cccccccccccc",
    "readings": [[0, 0, 0, 0], [2, 2, 0, 0]], "tests": [{"name": "TestOpenFromWaits", "elapsed": 10}],
    "spans": [{"kind": "create", "key": "storetest.makeTemplate", "at": 1, "seconds": 0.5, "attrs": {"database": "template", "from": "empty", "db": "tmpl9"}},
              {"kind": "prepare", "key": "storetest.OpenFrom", "at": 1.2, "seconds": 0.2, "attrs": {"database": "template", "db": "tmpl9"}}]}]}]}
EOF
tools synth "$work/m5ac" "$work/m5ac.json" "$repo"
REPORT_RUN=9000000006 report_of "$work/m5ac" "$work/users-synth-ac.txt" "$work/m5ac.md"
check "a callback that waits 200 ms and applies no migration: its seconds are the template's (0.50), the migration seconds 0" \
  "$(is "$(tools cell "$work/m5ac.md" "Database cost by package and job" "template s" "${storetest_row[@]}") $(tools cell "$work/m5ac.md" "Database cost by package and job" "migration s" "${storetest_row[@]}")" "0.50 0.00")"
moved=$(tools store-run-inside "$(ls "$work/m5ac/go-test-events-45/database-cost/"*.jsonl)" prepare)
REPORT_RUN=9000000006 report_of "$work/m5ac" "$work/users-synth-ac.txt" "$work/m5ac-moved.md"
check "with a store run of $moved s inside the callback, that run moves from the template's seconds to migrations" \
  "$(is "$(tools cell "$work/m5ac-moved.md" "Database cost by package and job" "template s" "${storetest_row[@]}") $(tools cell "$work/m5ac-moved.md" "Database cost by package and job" "migration s" "${storetest_row[@]}")" "0.40 $moved")"

echo "M5aj: the delivery history's deliverytest.Seed span is in internal/dispatch/api's seed seconds; set to 0, check names it"
seed=$(tools span-sum "$work/coherent/go-test-events-$race_api1" seed deliverytest -)
check "internal/dispatch/api's seed s in envoy-go-race-api is the span's $seed s" \
  "$(is "$(tools cell "$doc" "Database cost by package and job" "seed s" packages/envoy/internal/dispatch/api envoy-go-race-api)" "$seed")"
cp "$doc" "$work/m5aj.md"
tools set-cell "$work/m5aj.md" "Database cost by package and job" "seed s" 0 packages/envoy/internal/dispatch/api envoy-go-race-api
check_of "$work/m5aj.md" "$users" "$work/coherent"
fails_naming "check names that figure" \
  "row packages/envoy/internal/dispatch/api / envoy-go-race-api: seed s is '0' in the document and '$seed' from the artifacts"

# --------------------------------------------------------------------------- the phase rows

echo "M5g: the three phase rows"
check "the table's first three rows are the phases, in order" \
  "$(is "$(tools keys "$doc" "Database cost by package and job" 1 | sed -n 1,3p | tr '\n' '|')" \
    "phase 1: the API's parallel phase|phase 2: the legionfacts seed|phase 3: the dispatch/store migration tests|")"
deletion=TestEachDeletionOfStaleFactsReadsItsListOnce
facts_dir="$work/coherent/go-test-events-$leg5"
check "the second row's detail gives $deletion's own seed figure" \
  "$(is "$(tools cell "$doc" "Phase 2: the seeds of plans_test.go's tests" "seed s" "envoy-go / envoy-go (leg 5)" "$deletion")" \
    "$(tools span-sum "$facts_dir" seed - "$deletion")")"
check "... beside the other seeds" \
  "$(is "$(tools cell "$doc" "Phase 2: the seeds of plans_test.go's tests" "seed s" "envoy-go / envoy-go (leg 5)" TestReadClosedInReadsTheClosedFactsIndex)" \
    "$(tools span-sum "$facts_dir" seed - TestReadClosedInReadsTheClosedFactsIndex)")"
mapfile -t eight < <(tools seed-tests "$coherent_tree/packages/envoy/internal/dispatch/legionfacts/plans_test.go")
check "the detail lists the eight tests that call plans_test.go's seed" \
  "$(is "$(tools col "$doc" "Phase 2: the seeds of plans_test.go's tests" test | sort | tr '\n' ' ')" "$(printf '%s\n' "${eight[@]}" | sort | tr '\n' ' ')")"
check "... which are eight" "$(is "${#eight[@]}" 8)"
cp "$doc" "$work/m5g-swap.md"
tools swap "$work/m5g-swap.md" "Database cost by package and job" 0 1
check_of "$work/m5g-swap.md" "$users" "$work/coherent"
fails_naming "check exits 1 when two phase rows are swapped" 'its rows are out of order from phase 2: the legionfacts seed'
for test in "${eight[@]}"; do
  into=$(variant m5g-seed)
  if grep -q "\"Test\":\"$test\"" "$into/go-test-events-$leg5/legionfacts.jsonl"; then
    tools rm-spans "$into/go-test-events-$leg5" seed "$test"
  else
    tools add-test "$into/go-test-events-$leg5/legionfacts.jsonl" "$facts" "$test"
  fi
  check_of "$doc" "$users" "$into"
  fails_naming "with $test run and its seed span missing, check names it" "$test of plans_test.go ran with no seed span"
done

echo "M5m: TestMigrate0015BackfillsIssueRanksByProjectCreationOrder gets seed seconds and migration seconds, in the third phase row"
store_dir="$work/coherent/go-test-events-$race5"
m0015=TestMigrate0015BackfillsIssueRanksByProjectCreationOrder
check "its seed seconds run from its database's create to its first migration" \
  "$(is "$(tools cell "$doc" "Phase 3: the dispatch/store tests that migrated their own database" "seed s" "envoy-go-race / envoy-go-race (leg 5)" "$m0015")" \
    "$(tools seed-gap "$store_dir" "$m0015")")"
check "its migration seconds are those of its database, each second once" \
  "$(is "$(tools cell "$doc" "Phase 3: the dispatch/store tests that migrated their own database" "migration s" "envoy-go-race / envoy-go-race (leg 5)" "$m0015")" \
    "$(tools union-migrations "$store_dir" dispatch_test_74b609f11fb2852b)")"

echo "M5q: TestTheAnyRoleMigrationKeepsTheStoredHoldersAndTakesTheRoleGrammar appears once in the third phase row with both migrations' seconds"
anyrole=TestTheAnyRoleMigrationKeepsTheStoredHoldersAndTakesTheRoleGrammar
check "it appears once" \
  "$(is "$(tools col "$doc" "Phase 3: the dispatch/store tests that migrated their own database" test | grep -c "^$anyrole\$")" 1)"
check "with its two migrateThrough calls' seconds, the store runs inside them counted once" \
  "$(is "$(tools cell "$doc" "Phase 3: the dispatch/store tests that migrated their own database" "migration s" "envoy-go-race / envoy-go-race (leg 5)" "$anyrole")" \
    "$(tools span-sum "$store_dir" migrate store.migrateThrough "$anyrole")")"

echo "M5r: a daemon store test (store.apply then store.Migrate) and a dispatch store census test (applyMigration on a clone) count each migration second once"
check "packages/daemon/internal/store's migration seconds are its store runs', once" \
  "$(is "$(tools cell "$doc" "Database cost by package and job" "migration s" packages/daemon/internal/store daemon-go)" \
    "$(tools union-migrations "$work/coherent/go-test-events-$daemon2")")"
census_dir="$work/coherent/go-test-events-$race6"
check "internal/dispatch/store's migration seconds over both legs are each capture's, once" \
  "$(is "$(tools cell "$doc" "Database cost by package and job" "migration s" packages/envoy/internal/dispatch/store envoy-go-race)" \
    "$(python3 -c "print(f'{$(tools union-migrations "$store_dir") + $(tools union-migrations "$census_dir"):.2f}')")")"
check "the census test is in the third phase row with its clone's migration seconds" \
  "$(is "$(tools cell "$doc" "Phase 3: the dispatch/store tests that migrated their own database" "migration s" "envoy-go-race / envoy-go-race (leg 6)" TestCensusAdmitsTheBackfillIndexes)" \
    "$(tools union-migrations "$census_dir" dispatch_test_ef70a185d95870c9)")"

echo "M5s: the cipher store's migration tests give each migration's seconds once"
check "packages/envoy/internal/cipher/store's migration seconds are its captures', each migration once" \
  "$(is "$(tools cell "$doc" "Database cost by package and job" "migration s" packages/envoy/internal/cipher/store envoy-go)" \
    "$(tools union-migrations "$work/coherent/go-test-events-$leg2")")"

# ------------------------------------------------------------------- copies and own servers

echo "M5v: the copy of a test binary that TestATestsAdminStatementPastTheConnectEndStillRuns starts counts once, in its parent's execution"
copy_file="$past_dir/database-cost/1796436113121065964-33253-33266.jsonl"
check "its creates (from the copy's file) are the parent's row's clones, once" \
  "$(is "$(tools col "$doc" "Each binary" "clones from template" package packages/envoy/internal/dispatch/store/storetest) $(tools col "$doc" "Each binary" "clones from empty" package packages/envoy/internal/dispatch/store/storetest)" \
    "$(jq -s '[.[] | select(.kind == "create" and .attrs.database == "test" and .attrs.from == "template")] | length' "$copy_file") $(jq -s '[.[] | select(.kind == "create" and .attrs.database == "test" and .attrs.from == "empty")] | length' "$copy_file")")"
check "... between the parent's one before and one after reading" \
  "$(is "$(tools col "$doc" "Each binary's servers" server package packages/envoy/internal/dispatch/store/storetest)" "service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2")"
check "a binary that started no copy and made no database work passes with 0 clones" \
  "$(is "$(tools cell "$doc" "Database cost by package and job" "clones from template" packages/daemon/internal/daemon pi-legion)" 0)"
into=$(variant m5v)
rm "$into/go-test-events-$leg4/database-cost/1796436113121065964-33253-33266.jsonl"
check_of "$doc" "$users" "$into"
fails_naming "with only the copy's file removed, the parent's child line names it and check exits 1" \
  'a child line names a copy of the test binary whose span file 1796436113121065964-33253-33266.jsonl is missing'

echo "M5x: a server the test starts itself: its readings on its own line, the service's on the service"
launcher_file="$work/coherent/go-test-events-$daemon1/database-cost/1796436211357244583-34127-34133.jsonl"
for server in own:45ce651ce2b1 own:6d48852d8d8b; do
  check "the launcher rig's $server has its own line, its delta its two readings'" \
    "$(is "$(tools col "$doc" "Each binary's servers" "num_requested delta" server "$server")" "$(tools reading-delta "$launcher_file" "$server")")"
done
check "the CI service keeps its own readings" \
  "$(is "$(tools col "$doc" "Each binary's servers" "num_requested delta" server "service LEGION_TEST_PG_DSN fe7181c7d3a2" | sed -n 1p)" \
    "$(jq '.postgres[0].after.num_requested - .postgres[0].before.num_requested' "$work/coherent/go-test-events-$daemon1/cpu/1796436211357244583-34127.json")")"
into=$(variant m5x)
tools rm-spans "$into/go-test-events-$daemon1" server_reading TestPGDiskUnderTheFloorResetsAServerThatAnswersAndNamesWhatItHeld
report_of "$into" "$users" "$work/m5x.md"
check "with the own servers' readings removed, the row shows not read, never the service's figures" \
  "$(contains "$(tools cell "$work/m5x.md" "Database cost by package and job" "server num_requested delta" packages/daemon/internal/launcher daemon-go)" '^not read: own:')"
check_of "$work/m5x.md" "$users" "$into"
fails_naming "... and check names each own server lacking its readings" \
  'own:45ce651ce2b1 has 0 before readings and 0 after readings' 'own:6d48852d8d8b has 0 before readings and 0 after readings'
own_file="$work/coherent/go-test-events-$leg3/database-cost/1796436220199430205-34410-34416.jsonl"
check "the cipher storetest's two servers share one system identifier" \
  "$(is "$(jq -r 'select(.kind == "server_reading") | .attrs.reading.system_identifier' "$own_file" | sort -u | wc -l)" 1)"
check "... and are two lines, each with its readings, and the untouched directory none" \
  "$(is "$(tools col "$doc" "Each binary's servers" server package packages/envoy/internal/cipher/store/storetest | grep -c '^own:')" 2)"
into=$(variant m5x-one)
sed -i 's/own:8654111ee75f/own:3f4ea04ab673/g' "$into/go-test-events-$leg3/database-cost/1796436220199430205-34410-34416.jsonl"
check_of "$doc" "$users" "$into"
fails_naming "with both servers' readings under one id, check exits 1" 'own:3f4ea04ab673 has 2 before readings and 2 after readings'

echo "M5y: a PostgreSQL 16.2 server read from pg_stat_bgwriter gets a before and an after reading; with either removed check exits 1"
into=$(variant m5y)
daemon_store_file="$into/go-test-events-$daemon2/database-cost/1796436162916900621-33414-33419.jsonl"
left=TestMigrateAppliesALowerMigrationADatabaseAlreadyPastItLacks
tools add-reading "$daemon_store_file" "$left" before "$fixtures/pod-b3/pg16.2-pg-counters.jsonl"
tools add-reading "$daemon_store_file" "$left" after "$fixtures/pod-b3/pg16.2-pg-counters.jsonl"
report_of "$into" "$users" "$work/m5y.md"
check_of "$work/m5y.md" "$users" "$into"
check "both readings remain diagnostic; unavailable old-server counters and read windows refuse credit" "$(consistent_report "$work/m5y.md")"
check "the server's line reads pg_stat_bgwriter" \
  "$(is "$(tools col "$work/m5y.md" "Each binary's servers" source server own:20d83f62a542)" pg_stat_bgwriter)"
for phase in before after; do
  into=$(variant m5y-$phase)
  daemon_store_file="$into/go-test-events-$daemon2/database-cost/1796436162916900621-33414-33419.jsonl"
  other=$([ "$phase" = before ] && echo after || echo before)
  tools add-reading "$daemon_store_file" "$left" "$other" "$fixtures/pod-b3/pg16.2-pg-counters.jsonl"
  check_of "$work/m5y.md" "$users" "$into"
  fails_naming "with its $phase reading removed, check exits 1" "own:20d83f62a542 has .*0 $phase readings"
done

# ---------------------------------------------------------------------------- the server log

echo "M5an: a binary's server log is the difference of its readings' WAL positions, beside the binaries it overlaps and summed nowhere; no position, a null or bad one, one that went back and two runs of the server are not read"
cat >"$work/m5an.json" <<'EOF'
{"run": 9000000021, "jobs": [{"id": 101, "name": "envoy-go-race / envoy-go-race (leg 5)", "start": "2026-12-04T10:00:00Z", "seconds": 200,
  "binaries": [
   {"package": "packages/envoy/internal/dispatch/store", "at": 10, "wall": 20, "server": "cccccccccccc", "tests": [{"name": "TestA", "elapsed": 15}],
    "readings": [[0, 0, 0, 0, {"wal_insert_lsn": "0/1000000"}], [1, 1, 0, 0, {"wal_insert_lsn": "0/1800000"}]]},
   {"package": "packages/envoy/internal/dispatch/store", "at": 20, "wall": 20, "server": "cccccccccccc", "tests": [{"name": "TestB", "elapsed": 15}],
    "readings": [[0, 0, 0, 0, {"wal_insert_lsn": "0/1400000"}], [1, 1, 0, 0, {"wal_insert_lsn": "0/2000000"}]]},
   {"package": "packages/envoy/internal/dispatch/store", "at": 50, "wall": 5, "server": "cccccccccccc", "tests": [{"name": "TestC", "elapsed": 1}],
    "readings": [[1, 1, 0, 0, {"wal_insert_lsn": "0/2100000"}], [1, 1, 0, 0, {"wal_insert_lsn": "0/2000000"}]]},
   {"package": "packages/envoy/internal/dispatch/store", "at": 60, "wall": 5, "server": "cccccccccccc", "tests": [{"name": "TestD", "elapsed": 1}],
    "readings": [[1, 1, 0, 0], [1, 1, 0, 0]]},
   {"package": "packages/envoy/internal/dispatch/store", "at": 70, "wall": 5, "server": "cccccccccccc", "tests": [{"name": "TestE", "elapsed": 1}],
    "readings": [[1, 1, 0, 0, {"wal_insert_lsn": "0/2200000"}], [1, 1, 0, 0, {"wal_insert_lsn": null}]]},
   {"package": "packages/envoy/internal/dispatch/store", "at": 80, "wall": 5, "server": "cccccccccccc", "tests": [{"name": "TestF", "elapsed": 1}],
    "readings": [[1, 1, 0, 0, {"wal_insert_lsn": "zz"}], [1, 1, 0, 0, {"wal_insert_lsn": "0/2300000"}]]},
   {"package": "packages/envoy/internal/dispatch/store", "at": 90, "wall": 5, "server": "cccccccccccc", "tests": [{"name": "TestG", "elapsed": 1}],
    "readings": [[1, 1, 0, 0, {"wal_insert_lsn": "0/2300000"}], [0, 0, 0, 0, {"wal_insert_lsn": "0/80", "instance_id": "dddddddddddd"}]]}]}]}
EOF
tools synth "$work/m5an" "$work/m5an.json" "$repo"
REPORT_RUN=9000000021 report_of "$work/m5an" "$work/users-store.txt" "$work/m5an.md"
check "the two overlapping binaries each show the server's log during their own window, 8388608 and 12582912 bytes" \
  "$(is "$(tools col "$work/m5an.md" "Each binary's servers" "server WAL bytes" | sed -n 1,2p | tr '\n' '|')" "8388608|12582912|")"
check "... and each counts the other on the server, and the rest none" \
  "$(is "$(tools col "$work/m5an.md" "Each binary's servers" "other binaries on it" | tr '\n' '|')" "1|1|0|0|0|0|0|")"
check "no cell of the document adds the two windows up (20971520)" "$(is "$(grep -c '| 20971520 |' "$work/m5an.md" || true)" 0)"
check "a position that went back, readings with no position, a null position, one that is no pg_lsn and two runs of the server are each not read, never 0" \
  "$(is "$(tools col "$work/m5an.md" "Each binary's servers" "server WAL bytes" | sed -n '3,$p' | tr '\n' '|')" \
    "not read: the WAL position went back|not read: no WAL position in its readings|not read: the server gave no WAL position (it was in recovery)|not read: the WAL position 'zz' is no position|not read: the readings are of two runs of the server|")"

echo "M5ao: each job's own service log over its tests, from its readings before the first test and after the last; a job with no Postgres service is not listed, and a missing reading, two runs of the server, a reading not taken or a record whose line names a variable by no string is not read"
cat >"$work/m5ao.json" <<'EOF'
{"run": 9000000022, "jobs": [
  {"id": 111, "name": "envoy-go-race / envoy-go-race (leg 5)", "start": "2026-12-04T10:00:00Z", "seconds": 200,
   "binaries": [
    {"package": "packages/envoy/internal/dispatch/store", "at": 10, "wall": 20, "server": "cccccccccccc", "tests": [{"name": "TestA", "elapsed": 15}],
     "readings": [[0, 0, 0, 0, {"wal_insert_lsn": "0/1000000"}], [1, 1, 0, 0, {"wal_insert_lsn": "0/1800000"}]]},
    {"package": "packages/envoy/internal/dispatch/store", "at": 20, "wall": 20, "server": "cccccccccccc", "tests": [{"name": "TestB", "elapsed": 15}],
     "readings": [[0, 0, 0, 0, {"wal_insert_lsn": "0/1400000"}], [1, 1, 0, 0, {"wal_insert_lsn": "0/2000000"}]]}],
   "service": {"before": [{"var": "DISPATCH_TEST_DATABASE_URL", "vars": ["DISPATCH_TEST_DATABASE_URL", "BROKER_TEST_DATABASE_URL"],
                           "instance_id": "cccccccccccc", "wal_insert_lsn": "0/F00000"}],
               "after": [{"var": "DISPATCH_TEST_DATABASE_URL", "vars": ["DISPATCH_TEST_DATABASE_URL", "BROKER_TEST_DATABASE_URL"],
                          "instance_id": "cccccccccccc", "wal_insert_lsn": "0/2200000"}]}},
  {"id": 112, "name": "envoy-go-race / envoy-go-race (leg 6)", "start": "2026-12-04T10:00:00Z", "seconds": 100,
   "binaries": [{"package": "packages/envoy/internal/dispatch/store", "at": 10, "wall": 5, "tests": [{"name": "TestC", "elapsed": 1}]}],
   "service": {"before": [{"var": "DISPATCH_TEST_DATABASE_URL", "instance_id": "cccccccccccc", "wal_insert_lsn": "0/F00000"}]}},
  {"id": 113, "name": "envoy-go-race-api / envoy-go-race-api (leg 1)", "start": "2026-12-04T10:00:00Z", "seconds": 100,
   "binaries": [{"package": "packages/envoy/internal/dispatch/store", "at": 10, "wall": 5, "tests": [{"name": "TestD", "elapsed": 1}]}],
   "service": {"before": [{"var": "DISPATCH_TEST_DATABASE_URL", "instance_id": "cccccccccccc", "wal_insert_lsn": "0/F00000"}],
               "after": [{"var": "DISPATCH_TEST_DATABASE_URL", "instance_id": "eeeeeeeeeeee", "wal_insert_lsn": "0/100"}]}},
  {"id": 114, "name": "envoy-go-race-api / envoy-go-race-api (leg 2)", "start": "2026-12-04T10:00:00Z", "seconds": 100,
   "binaries": [{"package": "packages/envoy/internal/dispatch/store", "at": 10, "wall": 5, "tests": [{"name": "TestE", "elapsed": 1}]}],
   "service": {"before": "no reader",
               "after": [{"var": "DISPATCH_TEST_DATABASE_URL", "instance_id": "cccccccccccc", "wal_insert_lsn": "0/1000000"}]}},
  {"id": 115, "name": "envoy-go-race-api / envoy-go-race-api (leg 3)", "start": "2026-12-04T10:00:00Z", "seconds": 100,
   "binaries": [{"package": "packages/envoy/internal/dispatch/store", "at": 10, "wall": 5, "tests": [{"name": "TestF", "elapsed": 1}]}],
   "service": {"before": [{"var": "DISPATCH_TEST_DATABASE_URL", "unread": "connect failed"}],
               "after": [{"var": "DISPATCH_TEST_DATABASE_URL", "instance_id": "cccccccccccc", "wal_insert_lsn": "0/1000000"}]}},
  {"id": 116, "name": "daemon-go / daemon-go (leg 1)", "start": "2026-12-04T10:00:00Z", "seconds": 100,
   "binaries": [{"package": "packages/envoy/internal/dispatch/store", "at": 10, "wall": 5, "tests": [{"name": "TestG", "elapsed": 1}]}]},
  {"id": 118, "name": "daemon-go / daemon-go (leg 2)", "start": "2026-12-04T10:00:00Z", "seconds": 100,
   "binaries": [{"package": "packages/envoy/internal/dispatch/store", "at": 10, "wall": 5, "tests": [{"name": "TestI", "elapsed": 1}]}],
   "service": {"before": [{"var": "DISPATCH_TEST_DATABASE_URL", "instance_id": "cccccccccccc", "wal_insert_lsn": "0/F00000"}],
               "after": [{"var": "DISPATCH_TEST_DATABASE_URL", "vars": [{}], "instance_id": "cccccccccccc", "wal_insert_lsn": "0/1000000"}]}},
  {"id": 117, "name": "text-checks / text-checks", "start": "2026-12-04T10:00:00Z", "seconds": 100,
   "binaries": [{"package": "packages/envoy/internal/dispatch/store", "at": 10, "wall": 5, "tests": [{"name": "TestH", "elapsed": 1}]}]}]}
EOF
tools synth "$work/m5ao" "$work/m5ao.json" "$repo"
REPORT_RUN=9000000022 report_of "$work/m5ao" "$work/users-store.txt" "$work/m5ao.md"
service_table="Each job's own service over its tests"
check "the jobs with a Postgres service, each once, by name, and no job without one" \
  "$(is "$(tools col "$work/m5ao.md" "$service_table" job | tr '\n' '|')" \
    "daemon-go / daemon-go (leg 1)|daemon-go / daemon-go (leg 2)|envoy-go-race / envoy-go-race (leg 5)|envoy-go-race / envoy-go-race (leg 6)|envoy-go-race-api / envoy-go-race-api (leg 1)|envoy-go-race-api / envoy-go-race-api (leg 2)|envoy-go-race-api / envoy-go-race-api (leg 3)|")"
check "the job whose two binaries overlap shows its service's log over its tests, 19922944 bytes, which is no sum of their windows" \
  "$(is "$(tools cell "$work/m5ao.md" "$service_table" "WAL bytes" "envoy-go-race / envoy-go-race (leg 5)" "service DISPATCH_TEST_DATABASE_URL cccccccccccc")" 19922944)"
check "... while each of the two binaries shows the server's log during its own window" \
  "$(is "$(tools col "$work/m5ao.md" "Each binary's servers" "server WAL bytes" job "envoy-go-race / envoy-go-race (leg 5)" | tr '\n' '|')" "8388608|12582912|")"
check "a run from before the readings, a record whose line names a variable by no string, a missing reading after the tests, two runs of the server, a reading not taken and a server not read are each not read, never 0" \
  "$(is "$(tools col "$work/m5ao.md" "$service_table" "WAL bytes" | tr '\n' '|')" \
    "not read: the artifact holds no pg-service/before.json|not read: pg-service/after.json is no reading|19922944|not read: the artifact holds no pg-service/after.json|not read: the readings are of two runs of the server|not read: no reader before the tests|not read: connect failed before the tests|")"
check_of "$work/m5ao.md" "$work/users-store.txt" "$work/m5ao"
check "check passes the report, every job figure measured again" "$(is "$code" 0)"
[ "$code" = 0 ] || head -n 20 <<<"$out" | sed 's/^/    /'

echo "M5aq: a file copy requests two checkpoints, a create through the log none, a drop one, and a create of a strategy the reader does not know leaves the figure not read"
cat >"$work/m5aq.json" <<'EOF'
{"run": 9000000023, "jobs": [{"id": 121, "name": "envoy-go-race / envoy-go-race (leg 5)", "start": "2026-12-04T10:00:00Z", "seconds": 100,
  "binaries": [
   {"package": "packages/envoy/internal/dispatch/store", "at": 10, "wall": 20, "server": "ffffffffffff", "readings": [[0, 0, 0, 0], [0, 0, 0, 0]],
    "tests": [{"name": "TestA", "elapsed": 15}],
    "spans": [{"kind": "create", "key": "testdb.DatabaseOn", "test": "TestA", "at": 1, "seconds": 0.1, "attrs": {"database": "test", "from": "template", "db": "a"}},
              {"kind": "create", "key": "testdb.DatabaseOn", "test": "TestA", "at": 2, "seconds": 0.1,
               "attrs": {"database": "test", "from": "template", "db": "b", "strategy": "file_copy"}},
              {"kind": "create", "key": "testdb.DatabaseOn", "test": "TestA", "at": 3, "seconds": 0.1,
               "attrs": {"database": "test", "from": "template", "db": "c", "strategy": "wal_log"}},
              {"kind": "drop", "key": "testdb.DatabaseOn", "test": "TestA", "at": 4, "seconds": 0.05, "attrs": {"database": "test", "db": "c"}}]},
   {"package": "packages/envoy/internal/dispatch/store", "at": 40, "wall": 10, "server": "ffffffffffff", "readings": [[0, 0, 0, 0], [0, 0, 0, 0]],
    "tests": [{"name": "TestB", "elapsed": 5}],
    "spans": [{"kind": "create", "key": "testdb.DatabaseOn", "test": "TestB", "at": 1, "seconds": 0.1,
               "attrs": {"database": "test", "from": "template", "db": "d", "strategy": "wal-log"}}]}]}]}
EOF
tools synth "$work/m5aq" "$work/m5aq.json" "$repo"
REPORT_RUN=9000000023 report_of "$work/m5aq" "$work/users-store.txt" "$work/m5aq.md"
check "file_copy and wal_log have their exact counts; an unknown strategy remains a labelled gap in both consumers" \
  "$(is "$(tools col "$work/m5aq.md" "Each binary" "checkpoints requested" | sed -n 1p)|$(tools col "$work/m5aq.md" "Each binary's servers" "checkpoints requested" | sed -n 1p)" "5|5")"
check "neither consumer invents zero for wal-log" \
  "$(is "$(contains "$(tools col "$work/m5aq.md" "Each binary" "checkpoints requested")" "unknown strategy 'wal-log'")|$(contains "$(tools col "$work/m5aq.md" "Each binary's servers" "checkpoints requested")" "unknown strategy 'wal-log'")" "true|true")"

# --------------------------------------------------------------------------- the readers' bounds

# bounded <args...>: the reader under M5ar's bound, an address space of 160 MiB (ulimit -v 163840);
# sets out, its stdout and stderr, and code.
bounded() {
  set +e
  out=$(cd "$repo" && ulimit -v 163840 && python3 "$reader" "$@" 2>&1)
  code=$?
  set -e
}

echo "M5ar: report over a span file of 200 MiB of lines with no start, which read_spans drops, completes under a 160 MiB address space, which a read of the whole file exceeds"
cat >"$work/m5ar.json" <<'EOF'
{"run": 9000000024, "jobs": [{"id": 131, "name": "envoy-go-race / envoy-go-race (leg 5)", "start": "2026-12-04T10:00:00Z", "seconds": 100,
  "binaries": [{"package": "packages/envoy/internal/dispatch/store", "at": 10, "wall": 20, "tests": [{"name": "TestA", "elapsed": 15}],
    "spans": [{"kind": "create", "key": "storetest.clone", "test": "TestA", "at": 1, "seconds": 2, "attrs": {"database": "test", "from": "template", "db": "r1"}}]}]}]}
EOF
tools synth "$work/m5ar" "$work/m5ar.json" "$repo"
REPORT_RUN=9000000024 report_of "$work/m5ar" "$work/users-store.txt" "$work/m5ar.md"
m5ar_files=("$work/m5ar/go-test-events-131/database-cost/"*.jsonl)
m5ar_spans=${m5ar_files[0]}
tools pad-spans "$m5ar_spans" 200
check "the binary's one span file now holds 200 MiB beside its own lines" \
  "$(is "${#m5ar_files[@]} $(($(stat -c %s "$m5ar_spans") >> 20))" "1 200")"
bounded report --into "$work/m5ar" --users "$work/users-store.txt" --run 9000000024 --repo "$repo"
check "report over it completes under the bound" "$(is "$code" 0)"
[ "$code" = 0 ] || head -n 20 <<<"$out" | sed 's/^/    /'
check "... and prints the document of the run without those lines, which give no span and no lack" \
  "$(is "$out" "$(cat "$work/m5ar.md")")"
set +e
whole=$(ulimit -v 163840 && python3 -c 'import pathlib, sys
pathlib.Path(sys.argv[1]).read_text(encoding="utf-8", errors="replace").split("\n")' "$m5ar_spans" 2>&1)
whole_code=$?
set -e
check "under the same bound, reading the whole file into memory at once runs out of it, so the bound holds a reader of spans to reading a line at a time" \
  "$([ "$whole_code" != 0 ] && contains "$whole" MemoryError || echo false)"
rm -rf "${work:?}/m5ar"

# ---------------------------------------------------------------------------- the skip counter

echo "M5p: #6868's control cases: real ones are executions of their own, events-ci and events-tee-fail report-only"
into="$work/m5p"
tools page "$into" "$historical" "$skips"
cp "$historical/run.json" "$into/"
cp -R "$fixtures/pr6868-skip-counter/go-test-events-143658482325" "$into/go-test-events-$skips"
report_of "$into" "$work/users-api.txt" "$work/m5p.md"
cases=$(tools col "$work/m5p.md" "Each binary" job)
check "the kept case is an execution of its own" "$(contains "$cases" '^envoy-go / envoy-go (skip counter) case kept$')"
check "events-ci and events-tee-fail add nothing" "$(lacks "$cases" 'case events-')"
check_of "$work/m5p.md" "$work/users-api.txt" "$into"
check "with every row, check names no case execution with no row" "$(lacks "$out" 'has no row')"
kept_row=$(tools col "$work/m5p.md" "Each binary" binary job "envoy-go / envoy-go (skip counter) case kept")
rm "$into/go-test-events-$skips/cpu/$kept_row.json"
check_of "$work/m5p.md" "$work/users-api.txt" "$into"
fails_naming "with only the kept case's row removed, check names its execution as one with no row" \
  "case kept $envoy/internal/dispatch/api in controls/database-skips.test.sh/kept/.* has no row"
historical_job "$work/hist-skips" "$skips"
planted_row=$(tools row-with "$work/hist-skips/go-test-events-$skips/cpu" TestPlantedSkip internal/dispatch/api | sed -n 1p)
check_of "$work/m5p.md" "$work/users-api.txt" "$work/hist-skips"
fails_naming "over the historical artifact, check names the row of internal/dispatch/api running TestPlantedSkip as a binary with no events" \
  "row $planted_row \($envoy/internal/dispatch/api, api.test\): a binary with no events"

echo "M5ah: the pod run of database-skips.test.sh passes; each case's lost evidence fails, by case"
check "the coherent run's skip counter passes (above), and events-ci, marked stand-in, adds no lack" "$(lacks "$baseline_failures" 'events-ci')"
into=$(variant m5ah-none)
skip_dir="$into/go-test-events-$skips"
rm -r "$skip_dir/controls/database-skips.test.sh/planted-internal-cipher-api-none"
rm "$skip_dir/cpu/1796434697169440000-19436.json"
check_of "$doc" "$users" "$into"
fails_naming "with all evidence of planted-internal-cipher-api-none removed, check names that case" \
  'case planted-internal-cipher-api-none ran the real go and controls/database-skips.test.sh/planted-internal-cipher-api-none/ is not in the artifact'
into=$(variant m5ah-empty)
skip_dir="$into/go-test-events-$skips"
: >"$skip_dir/controls/database-skips.test.sh/planted-internal-cipher-api/database-skips-XvoLt7.jsonl"
rm -r "$skip_dir/controls/database-skips.test.sh/planted-internal-cipher-api/database-cost"
rm "$skip_dir/cpu/1796434686484091766-19262.json"
check_of "$doc" "$users" "$into"
fails_naming "with planted-internal-cipher-api's events emptied and its rows and spans removed, check names that case" \
  'case planted-internal-cipher-api \./internal/cipher/api/: the case ran the real go on it and its controls hold no execution of it'
check "... and events-ci, empty by design, still adds no lack" "$(lacks "$out" 'events-ci')"
into=$(variant m5ah-table)
skip_dir="$into/go-test-events-$skips"
tools drop-package "$skip_dir/controls/database-skips.test.sh/table-skip/database-skips-m8o5jJ.jsonl" "$envoy/internal/cipher/api"
rm "$skip_dir/cpu/1796435116139147860-25451.json" "$skip_dir/controls/database-skips.test.sh/table-skip/database-cost/1796435116139147860-25451-25457.jsonl"
check_of "$doc" "$users" "$into"
fails_naming "with only table-skip's internal/cipher/api execution removed, check names table-skip ./internal/cipher/api/" \
  'case table-skip \./internal/cipher/api/: the case ran the real go on it'
check "... and not its internal/fold execution" "$(lacks "$out" 'case table-skip \./internal/fold/')"
into=$(variant m5ah-log)
rm "$into/job-$skips.log"
check_of "$doc" "$users" "$into"
fails_naming "with job.log withheld, check names the job" \
  'envoy-go / envoy-go \(skip counter\): the job runs database-skips.test.sh and the run holds no log of it'

echo "M5ae: the backend-count call of the skip counter's job"
into=$(variant m5ae)
skip_dir="$into/go-test-events-$skips"
rm "$skip_dir/backend-count-4v5wKK.jsonl" "$skip_dir/cpu/1796436200981248474-33749.json" "$skip_dir/cpu/1796436200983162124-33748.json"
rm "$skip_dir/database-cost/1796436200981248474-33749-33759.jsonl" "$skip_dir/database-cost/1796436200983162124-33748-33760.jsonl"
check_of "$doc" "$users" "$into"
fails_naming "with the pod call's events file, rows and spans removed, check names backend-count.sh ./cmd/cipher/ ./internal/cipher/api/" \
  'runs backend-count.sh \./cmd/cipher/ \./internal/cipher/api/ and the artifact holds no backend-count-\*.jsonl'
into="$work/hist-skips-cut"
rm -rf "$into"
cp -R "$work/hist-skips" "$into"
rm "$into/go-test-events-$skips/backend-count-mcoVVQ.jsonl" "$into/go-test-events-$skips/cpu/1796376723592173158-3450.json" \
  "$into/go-test-events-$skips/cpu/1796376723592173246-3451.json"
check_of "$work/m5p.md" "$work/users-api.txt" "$into"
fails_naming "over the historical artifact with its backend-count file and those rows removed, check names that call" \
  'runs backend-count.sh \./cmd/cipher/ \./internal/cipher/api/ and the artifact holds no backend-count-\*.jsonl'

echo "M5bl: each cache restore's outcome, from its step's group of its job's log as the pinned actions print it, over B14's logs: an exact hit, a hit on a fallback key and a job with no restore step, captured; a miss, a miss under fail-on-cache-miss, no restore line and no group, made from actions/cache's source; a cancelled step read from its log; a measured job's restore with no log or no step on its page, a gap"
restores="Cache restores of the run's jobs"
restore_step=actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9
skips_job="envoy-go / envoy-go (skip counter)"
fallback_key=go-envoy-test-Linux-ARM64-go1.27.3-79fa3b94d1a56355b5eb219da880b242b71dfe78
# restore_of <doc> <job> <column>: that column of the job's restore step in the doc's restores table.
restore_of() { tools cell "$1" "$restores" "$3" "$2" "$restore_step"; }
# restore_gap_of: true/false for check: check (out) names the skip counter's restore as not read.
restore_gap_of() { contains "$out" "^check: $skips_job: .*$restore_step: not read"; }
report_of "$work/hist-skips" "$work/users-api.txt" "$work/m5bl-fallback.md"
check "the skip counter's captured log restored another entry than its key's: a hit on a fallback key, named, with the key and restore keys its group printed, required of a job the run measures" \
  "$(is "$(restore_of "$work/m5bl-fallback.md" "$skips_job" outcome)|$(restore_of "$work/m5bl-fallback.md" "$skips_job" key)|$(restore_of "$work/m5bl-fallback.md" "$skips_job" "restore keys")|$(restore_of "$work/m5bl-fallback.md" "$skips_job" "fail on miss")|$(restore_of "$work/m5bl-fallback.md" "$skips_job" required)" \
    "hit on a fallback key: $fallback_key|go-envoy-test-Linux-ARM64-go1.27.3|go-envoy-test-Linux-ARM64-|false|yes")"
check_of "$work/m5bl-fallback.md" "$work/users-api.txt" "$work/hist-skips"
check "... a read outcome, which check names no gap of" "$(lacks "$out" "$restore_step: not read")"
b14="$fixtures/b14-exact"
mkdir -p "$work/m5bl-exact"
cp "$b14/jobs-page-1.json" "$b14/run.json" "$work/m5bl-exact/"
cp "$b14/log-147136319002.txt" "$work/m5bl-exact/job-147136319002.log"
REPORT_RUN=47964434462 report_of "$work/m5bl-exact" "$work/users-api.txt" "$work/m5bl-exact.md"
check "docs / build's captured log restored its key's own entry: an exact hit, listed as its log shows it of a job the run measures nothing of" \
  "$(is "$(restore_of "$work/m5bl-exact.md" "docs / build" outcome)|$(restore_of "$work/m5bl-exact.md" "docs / build" key)|$(restore_of "$work/m5bl-exact.md" "docs / build" required)" \
    "exact hit: go-docs-Linux-X64-go1.27.3|go-docs-Linux-X64-go1.27.3|no")"
check "text-checks, whose workflow job has no restore step (its setup-go's cache is false), says so (the coherent run)" \
  "$(is "$(tools cell "$doc" "$restores" outcome "text-checks / text-checks" none)" "no restore step")"
while read -r variant outcome gap; do
  into="$work/m5bl-$variant"
  rm -rf "$into"
  cp -R "$work/hist-skips" "$into"
  tools restore-variant "$historical/log-$skips.txt" "$into/job-$skips.log" "$variant"
  report_of "$into" "$work/users-api.txt" "$work/m5bl-$variant.md"
  check "with the restore's lines made $variant from actions/cache's source, its outcome reads as $outcome" \
    "$(contains "$(restore_of "$work/m5bl-$variant.md" "$skips_job" outcome)" "$outcome")"
  check_of "$work/m5bl-$variant.md" "$work/users-api.txt" "$into"
  check "... and check names it as a gap: $gap" "$(is "$(restore_gap_of)" "$gap")"
done <<'EOF'
miss ^miss: false
fail-miss ^miss,.*fail-on-cache-miss false
none ^not.read:.*restore.line true
no-group ^not.read:.*group true
EOF
check "the miss under fail-on-cache-miss reads the input its group printed" \
  "$(is "$(restore_of "$work/m5bl-fail-miss.md" "$skips_job" "fail on miss")" true)"
# A cancelled job, as a jobs page gives it: the job and the step it was in are cancelled, each later
# step but its post steps and `Complete job` is skipped. The restore step is that step: it started,
# so its log, not its conclusion, says what it did.
for lines in whole none; do
  into="$work/m5bl-cancelled-$lines"
  rm -rf "$into"
  cp -R "$work/hist-skips" "$into"
  [ "$lines" = whole ] || tools restore-variant "$historical/log-$skips.txt" "$into/job-$skips.log" none
  jq -c --arg step "Run $restore_step" '.jobs[] |= (.conclusion = "cancelled" |
      (.steps | map(select(.name == $step)) | .[0].number) as $at |
      .steps |= map(if .number == $at then .conclusion = "cancelled"
        elif .number > $at and (.name | startswith("Post ") | not) and .name != "Complete job" then .conclusion = "skipped"
        else . end))' "$work/hist-skips/jobs-page-1.json" >"$into/jobs-page-1.json"
  report_of "$into" "$work/users-api.txt" "$work/m5bl-cancelled-$lines.md"
  check_of "$work/m5bl-cancelled-$lines.md" "$work/users-api.txt" "$into"
  if [ "$lines" = whole ]; then
    check "a restore step cancelled in a cancelled job, its group's lines whole, reads the hit its log shows, which check names no gap of" \
      "$(is "$(restore_of "$work/m5bl-cancelled-whole.md" "$skips_job" outcome)|$(restore_gap_of)" "hit on a fallback key: $fallback_key|false")"
  else
    check "... and, with no restore line, reads not read, never did not run, a gap check names" \
      "$(is "$(contains "$(restore_of "$work/m5bl-cancelled-none.md" "$skips_job" outcome)" '^not read:')|$(restore_gap_of)" "true|true")"
  fi
done
# The run measures the skip counter (its artifact), so its restore is required: with no log and no
# collected.json, or with the restore step taken off its jobs page, it is not read, a gap.
into="$work/m5bl-nolog"
rm -rf "$into"
cp -R "$work/hist-skips" "$into"
rm "$into/job-$skips.log"
report_of "$into" "$work/users-api.txt" "$work/m5bl-nolog.md"
check_of "$work/m5bl-nolog.md" "$work/users-api.txt" "$into"
check "with the skip counter's log gone and no collected.json, its restore reads not read, required, a gap check names" \
  "$(is "$(contains "$(restore_of "$work/m5bl-nolog.md" "$skips_job" outcome)" '^not read:.*log')|$(restore_of "$work/m5bl-nolog.md" "$skips_job" required)|$(restore_gap_of)" "true|yes|true")"
into="$work/m5bl-nostep"
rm -rf "$into"
cp -R "$work/hist-skips" "$into"
jq -c --arg step "Run $restore_step" '.jobs[].steps |= map(select(.name != $step))' "$work/hist-skips/jobs-page-1.json" \
  >"$into/jobs-page-1.json"
report_of "$into" "$work/users-api.txt" "$work/m5bl-nostep.md"
check_of "$work/m5bl-nostep.md" "$work/users-api.txt" "$into"
check "with the restore step taken off the jobs page, the log's hit is not read as one: not read, never did not run, a gap check names" \
  "$(is "$(contains "$(restore_of "$work/m5bl-nostep.md" "$skips_job" outcome)" '^not read:')|$(restore_gap_of)" "true|true")"
# A local action the skip counter's job uses (ci-ok-report, its step `Report ci-ok when this job
# decides a merge-group run`, which its page shows ran) whose steps the reader cannot read is an
# unknown that may restore a cache, never no restore: over a copy of the run's tree with its
# action.yml gone, or planted to use itself, the job's restores hold it as not read, a gap.
ci_ok_step="Report ci-ok when this job decides a merge-group run"
for shape in missing cycle; do
  tree="$work/m5bl-action-$shape"
  rm -rf "$tree"
  cp -R "$tree_a" "$tree"
  # The row is the workflow's step where the action is not there, and the action's own step, which
  # uses it again, where it is.
  if [ "$shape" = missing ]; then
    rm "$tree/.github/actions/ci-ok-report/action.yml"
    row_step=$ci_ok_step
  else
    printf 'name: ci-ok-report\nruns:\n  using: composite\n  steps:\n    - uses: ./.github/actions/ci-ok-report\n' \
      >"$tree/.github/actions/ci-ok-report/action.yml"
    row_step=./.github/actions/ci-ok-report
  fi
  if ! (cd "$repo" && python3 "$reader" report --into "$work/hist-skips" --users "$work/users-api.txt" --run "$run" --repo "$tree") \
    >"$work/m5bl-action-$shape.md" 2>"$work/m5bl-action-$shape.err"; then
    echo "report failed over $tree:" >&2
    cat "$work/m5bl-action-$shape.err" >&2
    exit 1
  fi
  reader check --doc "$work/m5bl-action-$shape.md" --users "$work/users-api.txt" --into "$work/hist-skips" --repo "$tree"
  check "with ci-ok-report's action $shape, the skip counter's restores hold that step as not read, naming the action, and check names the gap" \
    "$(is "$(contains "$(tools cell "$work/m5bl-action-$shape.md" "$restores" outcome "$skips_job" "$row_step")" '^not read:.*ci-ok-report')|$(contains "$out" "^check: $skips_job: .*: not read: .*ci-ok-report")" \
      "true|true")"
done

# scratch_repo <dir>: a writable copy of the coherent run's reader inputs.
scratch_repo() {
  cp -R "$coherent_tree" "$1"
}

echo "M5af: the script table holds every script a ci-job step runs that writes into go-test-events"
scratch_repo "$work/repo-af"
cp "$tree_a/packages/envoy/scripts/backend-count.sh" "$work/repo-af/packages/envoy/scripts/backend-count-copy.sh"
awk '/^      - name: Test the database skip counter$/ {
       print "      - name: Count again"
       print "        run: packages/envoy/scripts/backend-count-copy.sh ./cmd/cipher/ -- TestEverySecretFormNamesTheSourceItUses"
     } { print }' "$tree_a/.github/workflows/ci-job-envoy-go.yaml" >"$work/repo-af/.github/workflows/ci-job-envoy-go.yaml"
reader check --doc "$doc" --users "$users" --into "$work/coherent" --repo "$work/repo-af"
fails_naming "a copy of backend-count.sh under another name in a step makes it fail" \
  'packages/envoy/scripts/backend-count-copy.sh, which a step of .github/workflows/ci-job-envoy-go.yaml job envoy-go-skips runs, writes into go-test-events'

echo "M5ag: the rig table holds every rig.test.ts row that runs batch-scored"
scratch_repo "$work/repo-ag"
cat >>"$work/repo-ag/packages/pi-legion/scripts/skill-scenarios/rig.test.ts" <<'EOF'

test("a planted row that starts a batch", () => {
  const ran = step(["batch-scored", "owner-walk", "1", "planted"]);
  expect(ran.code).toBe(0);
});
EOF
reader check --doc "$doc" --users "$users" --into "$work/coherent" --repo "$work/repo-ag"
fails_naming "a row added with such a call and no entry makes it fail" \
  'the test "a planted row that starts a batch" runs batch-scored and the reader.s RIG_BATCHES does not name it'

# ---------------------------------------------------------------------------------- pi-legion

echo "M5t: pi-legion's three packages, per batch, through collect against a stand-in gh"
served="$work/served-pi"
tools page "$served" "$historical" "$pi"
cp "$historical/run.json" "$served/"
cp -R "$fixtures/pod-b6/go-test-events" "$served/go-test-events-$pi"
cp -R "$historical/bun-test-reports-$pi" "$served/"
printf 'packages/daemon/internal/api\tdeps\npackages/daemon/internal/daemon\tboth\npackages/daemon/internal/workflow\tboth\n' >"$work/users-pi.txt"
: >"$GH_CALLS"
started=$(date +%s)
GH_FIXTURE="$served" GH_RATE_LIMIT_ONCE="$work/limited" reader collect --run "$run" --attempt 1 --into "$work/collected-pi" --repo "$tree_a"
waited=$(($(date +%s) - started))
check "collect, answered a rate limit first, waits until its reset and reads the run" "$(is "$code" 0)"
check "... having read gh api --include rate_limit" "$(contains "$(cat "$GH_CALLS")" '^api --include rate_limit$')"
check "... and waited for the reset ($waited s)" "$( [ "$waited" -ge 1 ] && echo true || echo false)"
check "collect records each job's artifacts" \
  "$(is "$(jq -r --arg id "$pi" '.jobs[$id] | "\(.events) \(.bun)"' "$work/collected-pi/collected.json")" "downloaded downloaded")"
check "... and, as the attempt has no job named changes, records none for its log" \
  "$(is "$(jq -r '.changes' "$work/collected-pi/collected.json")" "none: the attempt has no job named changes")"
report_of "$work/collected-pi" "$work/users-pi.txt" "$work/pi.md"
check_of "$work/pi.md" "$work/users-pi.txt" "$work/collected-pi"
# The served run holds no log of the pi-legion job, whose cache restore step ran, so collect asked for
# it and was refused (gh's 404): the collected run is incomplete there, and check says so, of that
# job's restore alone.
check "check of the collected pi-legion job names its unread cache restore, whose log GitHub did not serve, and nothing else" \
  "$(is "$code|$(only_failures '^check: pi-legion / pi-legion: .*: not read: .*HTTP 404')" "1|true")"
served_skips="$work/served-skips"
tools page "$served_skips" "$historical" "$skips" "$race_api3" "$changes" "$text_checks"
cp "$historical/run.json" "$served_skips/"
cp "$historical/log-$skips.txt" "$served_skips/job-$skips.log"
cp "$tip_a" "$served_skips/job-$changes.log"
cp -R "$historical/go-test-events-$skips" "$served_skips/"
: >"$GH_CALLS"
GH_FIXTURE="$served_skips" reader collect --run "$run" --attempt 1 --into "$work/collected-skips" --repo "$tree_a"
check "collect reads the skip counter's log through gh api --allow-escape-sequences" \
  "$(contains "$(cat "$GH_CALLS")" "^api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/$skips/logs\$")"
check "... keeps it byte for byte as job-<id>.log" \
  "$(cmp -s "$historical/log-$skips.txt" "$work/collected-skips/job-$skips.log" && echo true || echo false)"
check "... asks, unasked, for the log of envoy-go-race-api (leg 3), whose cache restore step its jobs page shows ran, and records GitHub's refusal of it" \
  "$(is "$(jq -r --arg b "$race_api3" '.jobs[$b].events' "$work/collected-skips/collected.json" | cut -d: -f1)|$(contains "$(jq -r --arg b "$race_api3" '.jobs[$b].log' "$work/collected-skips/collected.json")" "^none: .*jobs/$race_api3/logs.*HTTP 404")" \
    "none|true")"
check "... and asks no log of text-checks, whose workflow job has no restore step and runs no skip counter" \
  "$(is "$(jq -r --arg t "$text_checks" '.jobs[$t].log' "$work/collected-skips/collected.json")|$(contains "$(cat "$GH_CALLS")" "jobs/$text_checks/logs")" "null|false")"
check "collect reads the changes job's log through gh api --allow-escape-sequences" \
  "$(contains "$(cat "$GH_CALLS")" "^api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/$changes/logs\$")"
check "... keeps it byte for byte as job-<id>.log, and records it as downloaded" \
  "$(cmp -s "$tip_a" "$work/collected-skips/job-$changes.log" && is "$(jq -r --arg id "$changes" '"\(.jobs[$id].log) \(.changes)"' "$work/collected-skips/collected.json")" "downloaded null" || echo false)"
cp "$tip_a" "$served_skips/job-$race_api3.log"
: >"$GH_CALLS"
GH_FIXTURE="$served_skips" reader collect --run "$run" --attempt 1 --into "$work/collected-logs" --repo "$tree_a" --log text-checks
check "with leg 3's log served, collect keeps it byte for byte as the restore's evidence, with no flag asking for it" \
  "$(cmp -s "$tip_a" "$work/collected-logs/job-$race_api3.log" && is "$(jq -r --arg id "$race_api3" '.jobs[$id].log' "$work/collected-logs/collected.json")" downloaded || echo false)"
check "... and --log text-checks, a suite, asks besides for the log of its job, which nothing else asks for" \
  "$(is "$(contains "$(cat "$GH_CALLS")" "^api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/$text_checks/logs\$")|$(contains "$(jq -r --arg t "$text_checks" '.jobs[$t].log' "$work/collected-logs/collected.json")" "^none: .*HTTP 404")" \
    "true|true")"
tools page "$work/served-nochanges" "$historical" "$changes"
cp "$historical/run.json" "$work/served-nochanges/"
GH_FIXTURE="$work/served-nochanges" reader collect --run "$run" --attempt 1 --into "$work/collected-nochanges" --repo "$tree_a"
check "collect records a changes job whose log GitHub does not serve as having none, in gh's words" \
  "$(is "$code $(jq -r --arg id "$changes" '.jobs[$id].log' "$work/collected-nochanges/collected.json")" "0 none: gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/$changes/logs exited 1: gh: Not Found (HTTP 404)")"
check "the two runs of TestRigWorld in each batch are two executions each" \
  "$(is "$(tools col "$work/pi.md" "Each binary" binary package packages/daemon/internal/workflow | wc -l)" 4)"
rm -rf "$work/collected-pi-nobun"
mkdir -p "$work/served-nobun"
cp -R "$served/." "$work/served-nobun/"
rm -r "$work/served-nobun/bun-test-reports-$pi"
GH_FIXTURE="$work/served-nobun" reader collect --run "$run" --attempt 1 --into "$work/collected-nobun" --repo "$tree_a"
check "collect records a job with no bun report as having none" \
  "$(is "$(jq -r --arg id "$pi" '.jobs[$id].bun' "$work/collected-nobun/collected.json")" "none: no artifact bun-test-reports-$pi")"
check_of "$work/pi.md" "$work/users-pi.txt" "$work/collected-nobun"
fails_naming "with the bun report withheld, check names the job" \
  'pi-legion / pi-legion: the pi-legion job ran and the run holds no bun test report of it'
rm -rf "$work/collected-refused"
GH_FIXTURE="$served" GH_DOWNLOAD_500="go-test-events-$pi" reader collect --run "$run" --attempt 1 --into "$work/collected-refused" --repo "$tree_a"
check "collect goes on past an artifact GitHub refuses with an HTTP 500" "$(is "$code" 0)"
check "... and records that job's events as none, in GitHub's words" \
  "$(contains "$(jq -r --arg id "$pi" '.jobs[$id].events' "$work/collected-refused/collected.json")" "^none: GitHub refused the download of go-test-events-$pi: .*HTTP 500")"
check_of "$work/pi.md" "$work/users-pi.txt" "$work/collected-refused"
fails_naming "with its artifact refused, check names the job and holds the run no reading of it" \
  'pi-legion / pi-legion: GitHub refused the download of go-test-events-[0-9]+: .*HTTP 500.*; this run holds no reading of the job'
into="$work/collected-nocontrol"
cp -R "$work/collected-pi" "$into"
control_start=$(jq -r 'select(.Action == "start") | .Time' "$into/go-test-events-$pi"/pi-legion-control-workflow-TestRigWorld-1796435350861717569-30184.jsonl)
for id in $(tools rows-from "$into/go-test-events-$pi/cpu" "$(python3 -c "import calendar,sys; t='$control_start'; print(calendar.timegm(__import__('time').strptime(t[:19], '%Y-%m-%dT%H:%M:%S')) + float('0' + t[19:-1]))")"); do
  rm "$into/go-test-events-$pi/cpu/$id.json" "$into/go-test-events-$pi/database-cost/$id"-*.jsonl
done
rm "$into/go-test-events-$pi"/pi-legion-control-*.jsonl
check_of "$work/pi.md" "$work/users-pi.txt" "$into"
fails_naming "with the control batch's events, rows and spans removed, check names the control batch of that row" \
  'the control batch of the rig row "a notice kept before the launch' "has no execution of $daemon/internal/workflow"
into="$work/collected-onefile"
cp -R "$work/collected-pi" "$into"
rm "$into/go-test-events-$pi"/pi-legion-positive-api-TestRigPlanCheck-1796435332008587454-27126.jsonl
check_of "$work/pi.md" "$work/users-pi.txt" "$into"
fails_naming "with one run's events file removed, check names that package" "\($daemon/internal/api, api.test\): a binary with no events"

# ---------------------------------------------------------------------------------- the suites

cat >"$work/users-synth.txt" <<'EOF'
packages/envoy/cmd/cipherd	both
packages/envoy/cmd/dispatch	both
packages/envoy/internal/dispatch/store	both
packages/envoy/internal/dispatch/store/storetest	both
EOF

echo "M5j: each database cost on a job over the bar gets a disposition, whatever its size; the measured time decides"
cat >"$work/m5j.json" <<'EOF'
{"run": 9000000003, "jobs": [
 {"id": 51, "name": "dispatch-memory / dispatch-memory", "start": "2026-12-04T10:00:00Z", "seconds": 485,
  "binaries": [{"package": "packages/envoy/cmd/dispatch", "at": 5, "wall": 400, "tests": [{"name": "TestM", "elapsed": 300}],
    "spans": [{"kind": "create", "key": "storetest.clone", "test": "TestM", "at": 1, "seconds": 10, "attrs": {"database": "test", "from": "template", "db": "m1"}}]}]},
 {"id": 52, "name": "dispatch-multiprocess / dispatch-multiprocess", "start": "2026-12-04T10:00:00Z", "seconds": 600,
  "binaries": [{"package": "packages/envoy/cmd/dispatch", "at": 5, "wall": 500,
    "tests": [{"name": "TestP1", "elapsed": 200}, {"name": "TestP2", "at": 210, "elapsed": 200}],
    "spans": [{"kind": "create", "key": "storetest.clone", "test": "TestP1", "at": 1, "seconds": 30, "attrs": {"database": "test", "from": "template", "db": "p1"}},
              {"kind": "migrate", "key": "store.migrateThrough", "test": "TestP2", "at": 211, "seconds": 20, "attrs": {"db": "p2"}}]}]},
 {"id": 53, "name": "broker-multiprocess / broker-multiprocess", "start": "2026-12-04T10:00:00Z", "seconds": 500,
  "binaries": [{"package": "packages/envoy/cmd/cipherd", "at": 5, "wall": 450,
    "tests": [{"name": "TestB1", "elapsed": 200}, {"name": "TestB2", "at": 210, "elapsed": 200}],
    "spans": [{"kind": "create", "key": "storetest.clone", "test": "TestB1", "at": 1, "seconds": 30, "attrs": {"database": "test", "from": "template", "db": "b1"}},
              {"kind": "migrate", "key": "store.migrateThrough", "test": "TestB2", "at": 211, "seconds": 10, "attrs": {"db": "b2"}}]}]}]}
EOF
tools synth "$work/m5j" "$work/m5j.json" "$repo"
jq '.run = 9000000004 | .jobs = [.jobs[2] | .seconds = 495 | .binaries[0].wall = 420]' "$work/m5j.json" >"$work/m5j-after.json"
tools synth "$work/m5j-after" "$work/m5j-after.json" "$repo"
# Both sides of a cut are pull-request runs on one main tip, each with its changes job's log.
for into in "$work/m5j" "$work/m5j-after"; do tools changes "$into" 50 "$tip_a"; done
printf '%s\t%s\t%s\t%s\n' \
  packages/envoy/cmd/dispatch "dispatch-multiprocess / dispatch-multiprocess" clones "carried by #6073 (ACME-6363)" \
  packages/envoy/cmd/dispatch "dispatch-multiprocess / dispatch-multiprocess" migrations "what the test checks: TestP2" \
  packages/envoy/cmd/cipherd "broker-multiprocess / broker-multiprocess" clones "cut here (C9)" >"$work/m5j-dispositions.tsv"
printf 'packages/envoy/cmd/cipherd\tboth\npackages/envoy/cmd/dispatch\tboth\n' >"$work/users-m5j.txt"
# C9's two sides as check takes a finished cut: each side's run and its whole re-run, attempt 2.
for run_dir in m5j m5j-after; do
  mkdir -p "$work/c9/$run_dir"
  cp -R "$work/$run_dir" "$work/c9/$run_dir/attempt-1"
  tools rerun "$work/$run_dir" "$work/c9/$run_dir/attempt-2"
done
m5j_cut=(--cut C9 packages/envoy/cmd/cipherd "broker-multiprocess / broker-multiprocess" --before "$work/c9/m5j" --after "$work/c9/m5j-after")
REPORT_RUN=9000000003 report_of "$work/m5j" "$work/users-m5j.txt" "$work/m5j.md" --dispositions "$work/m5j-dispositions.tsv" "${m5j_cut[@]}"
check "the 485 s suite's one job over the bar lists its 10 s cost, with a disposition" \
  "$(is "$(tools cell "$work/m5j.md" "Database costs on dispatch-memory / dispatch-memory" disposition packages/envoy/cmd/dispatch clones)" TBD)"
check "... which is the next to take" \
  "$(contains "$(cat "$work/m5j.md")" 'dispatch-memory / dispatch-memory: the time that decides is its chain in this run, 485.00 s. It passes 480 s, so the next cost to take is packages/envoy/cmd/dispatch clones')"
check "the 600 s suite gives both its 30 s and its 20 s cost a disposition" \
  "$(is "$(tools col "$work/m5j.md" "Database costs on dispatch-multiprocess / dispatch-multiprocess" disposition | tr '\n' '|')" "carried by #6073 (ACME-6363)|what the test checks: TestP2|")"
check "... and, as other work holds it, says what the rest is: carried, the tests' subject and not database work" \
  "$(contains "$(cat "$work/m5j.md")" 'dispatch-multiprocess / dispatch-multiprocess: other work holds it over the bar: its run took 600.00 s here and no second attempt is given, so its time is 600.00 s; without all 50.00 s of its database wall share it would still take 550.00 s, over 480 s. Its line is not read: no second attempt given. With each cost it takes taken it would still take 600.00 s, over 480 s: 30.00 s carried, 20.00 s the tests. subject, 0.00 s whose line is not read and 550.00 s not database work.')"
check "... and gives each of its costs the outcome of its disposition" \
  "$(is "$(tools col "$work/m5j.md" "Database costs on dispatch-multiprocess / dispatch-multiprocess" "S6 outcome" | tr '\n' '|')" "carried part|the tests' subject|")"
check "the measured job still marks both the previous and next costs take under the absolute bar" \
  "$(is "$(tools col "$work/m5j.md" "Database costs on broker-multiprocess / broker-multiprocess" "S6 outcome" | tr '\n' '|')" "take|take|")"
check "the 485 s job less its 10 s is 475 s: database work decides it" \
  "$(is "$(tools cell "$work/m5j.md" "Jobs over the bar" kind "dispatch-memory / dispatch-memory")" "database work decides")"
check "the 600 s job less its 50 s is 550 s: other work holds it" \
  "$(is "$(tools cell "$work/m5j.md" "Jobs over the bar" kind "dispatch-multiprocess / dispatch-multiprocess")" "other work holds")"
check_of "$work/m5j.md" "$work/users-m5j.txt" "$work/m5j" "${m5j_cut[@]}"
check "check passes the report with its cut's runs, its outcomes reckoned from the document's own dispositions and the measured cut" "$(is "$code" 0)"
[ "$code" = 0 ] || head -n 20 <<<"$out" | sed 's/^/    /'
cp "$work/m5j.md" "$work/m5j-kind.md"
tools set-cell "$work/m5j-kind.md" "Jobs over the bar" kind "database work decides" "dispatch-multiprocess / dispatch-multiprocess"
check_of "$work/m5j-kind.md" "$work/users-m5j.txt" "$work/m5j" "${m5j_cut[@]}"
fails_naming "a job's kind that differs from the rules fails check, naming the job" \
  "table \"Jobs over the bar\", row dispatch-multiprocess / dispatch-multiprocess: kind is 'database work decides' in the document and 'other work holds' from the artifacts"
cp "$work/m5j.md" "$work/m5j-outcome.md"
tools set-cell "$work/m5j-outcome.md" "Database costs on dispatch-memory / dispatch-memory" "S6 outcome" "no cost needed" \
  packages/envoy/cmd/dispatch clones
check_of "$work/m5j-outcome.md" "$work/users-m5j.txt" "$work/m5j" "${m5j_cut[@]}"
fails_naming "a cost's outcome that differs from the rules fails check, naming the cost" \
  "table \"Database costs on dispatch-memory / dispatch-memory\", row packages/envoy/cmd/dispatch / clones / test database: S6 outcome is 'no cost needed' in the document and 'take' from the artifacts"

echo "M5j: a job that other work holds takes each cost at or above its line, the larger of 15 s and its two runs' difference"
jq '.run = 9000000007 | .jobs = [.jobs[1]]' "$work/m5j.json" >"$work/m5j-line.json"
tools synth "$work/m5j-line" "$work/m5j-line.json" "$repo"
printf 'packages/envoy/cmd/dispatch\tboth\n' >"$work/users-dispatch.txt"
for spread in 12 25; do
  jq --argjson s "$((600 - spread))" '.run = 9000000008 | .jobs = [.jobs[1] | .seconds = $s | del(.binaries)]' "$work/m5j.json" >"$work/m5j-second-$spread.json"
  tools synth "$work/m5j-second-$spread" "$work/m5j-second-$spread.json" "$repo"
  REPORT_RUN=9000000007 report_of "$work/m5j-line" "$work/users-dispatch.txt" "$work/m5j-line-$spread.md" --second "$work/m5j-second-$spread"
done
job52="dispatch-multiprocess / dispatch-multiprocess"
check "with its two runs 12 s apart, its line is 15 s" \
  "$(is "$(tools cell "$work/m5j-line-12.md" "Jobs over the bar" "line s" "$job52")" 15.00)"
check "... and both its 30 s and its 20 s cost are taken" \
  "$(is "$(tools col "$work/m5j-line-12.md" "Database costs on $job52" "S6 outcome" | tr '\n' '|')" "take|take|")"
check "with its two runs 25 s apart, its line is 25 s" \
  "$(is "$(tools cell "$work/m5j-line-25.md" "Jobs over the bar" "line s" "$job52")" 25.00)"
check "... its 30 s cost is taken and its 20 s cost is below its run-to-run spread" \
  "$(is "$(tools col "$work/m5j-line-25.md" "Database costs on $job52" "S6 outcome" | tr '\n' '|')" "take|below the job's run-to-run spread (line 25.00 s)|")"
check "... which the note says, with the 20 s below its line" \
  "$(contains "$(cat "$work/m5j-line-25.md")" 'Its line is 25.00 s, the larger of 15 s and the 25.00 s between its two runs: .* 20.00 s below its line and 550.00 s not database work.')"
check "the run names its second attempt" "$(contains "$(cat "$work/m5j-line-25.md")" '^| second attempt | run 9000000008, attempt 1 |$')"
reader check --doc "$work/m5j-line-25.md" --users "$work/users-dispatch.txt" --into "$work/m5j-line" --repo "$repo" --second "$work/m5j-second-25"
check "check --second passes the report" "$(is "$code" 0)"
[ "$code" = 0 ] || head -n 20 <<<"$out" | sed 's/^/    /'
reader check --doc "$work/m5j-line-25.md" --users "$work/users-dispatch.txt" --into "$work/m5j-line" --repo "$repo" --second "$work/m5j-second-12"
fails_naming "check against the second attempt whose run is 12 s apart names the line that differs" \
  "table \"Jobs over the bar\", row $job52: line s is '25.00' in the document and '15.00' from the artifacts"

echo "M5at: a second attempt whose job failed or was cancelled gives the job no second time, and report says the job over the bar has no successful second run"
# The second attempt's run of the 600 s job takes 650 s, so a second time that a failed or cancelled
# run supplied would show as the job's time and as a line of 50 s.
jq '.run = 9000000026 | .jobs = [.jobs[1] | .seconds = 650 | del(.binaries)]' "$work/m5j.json" >"$work/m5at-second.json"
tools synth "$work/m5at-second-success" "$work/m5at-second.json" "$repo"
# over_bar <doc> <column>: the cell of the 600 s job's row of the jobs over the bar.
over_bar() { tools cell "$1" "Jobs over the bar" "$2" "$job52"; }
REPORT_RUN=9000000007 report_of "$work/m5j-line" "$work/users-dispatch.txt" "$work/m5at-success.md" --second "$work/m5at-second-success"
check "a successful 650 s run in the second attempt is the job's second run, its time, and with its 600 s run here its line of 50 s" \
  "$(is "$(over_bar "$work/m5at-success.md" "second run s")|$(over_bar "$work/m5at-success.md" "time s")|$(over_bar "$work/m5at-success.md" "line s")" \
    "650.00|650.00|50.00")"
for result in failure cancelled; do
  second="$work/m5at-second-$result"
  rm -rf "$second"
  cp -R "$work/m5at-second-success" "$second"
  tools job-result "$second" "$job52" "{\"status\":\"completed\",\"conclusion\":\"$result\"}"
  at_doc="$work/m5at-$result.md"
  REPORT_RUN=9000000007 report_of "$work/m5j-line" "$work/users-dispatch.txt" "$at_doc" --second "$second"
  why="the second attempt holds no successful run of it: its run there has status 'completed' and conclusion '$result'"
  check "with the second attempt's run $result, the job's time is its 600 s run here and not the 650 s run there" \
    "$(is "$(over_bar "$at_doc" "time s")" 600.00)"
  check "... its second run and its line are not read, naming that run's status and conclusion" \
    "$(is "$(over_bar "$at_doc" "second run s")|$(over_bar "$at_doc" "line s")" "not read: $why|not read: $why")"
  check "... the run's lacks name the job over the bar whose line cannot be read" \
    "$(is "$(tools col "$at_doc" Lacks lack | grep -cxF "$job52: the job is over the bar and $why: cannot read its line" || true)" 1)"
  check "... and the document lists that run with its status and conclusion, as a fact of the run" \
    "$(is "$(tools keys "$at_doc" "Jobs whose run is no measurement" 4)" "run 9000000026, attempt 1 / $job52 / completed / $result")"
  reader check --doc "$at_doc" --users "$work/users-dispatch.txt" --into "$work/m5j-line" --repo "$repo" --second "$second"
  fails_naming "... and check fails naming the job whose line it cannot read" \
    "^check: $job52: the job is over the bar and $why: cannot read its line\$"
done

echo "M5at: a failed job of the run itself gives no time: it is listed with its status and conclusion, its figures are still read, and a successful second attempt's run is its time"
cp -R "$work/m5j-line" "$work/m5at-failed"
tools job-result "$work/m5at-failed" "$job52" '{"status":"completed","conclusion":"failure"}'
REPORT_RUN=9000000007 report_of "$work/m5at-failed" "$work/users-dispatch.txt" "$work/m5at-failed.md"
check "with no second attempt, its suite has no work path and no job is over the bar" \
  "$(is "$(tools keys "$work/m5at-failed.md" Suites 1)|$(tools keys "$work/m5at-failed.md" "Jobs over the bar" 1)" "none|none")"
check "... the document lists the job with its status and conclusion" \
  "$(is "$(tools keys "$work/m5at-failed.md" "Jobs whose run is no measurement" 4)" "run 9000000007, attempt 1 / $job52 / completed / failure")"
check "... and the diagnostic figures of its binary are still read" \
  "$(is "$(tools col "$work/m5at-failed.md" "Each binary" "elapsed s" package packages/envoy/cmd/dispatch)" 500.03)"
REPORT_RUN=9000000007 report_of "$work/m5at-failed" "$work/users-dispatch.txt" "$work/m5at-failed-second.md" --second "$work/m5at-second-success"
no_this="not read: its run here has status 'completed' and conclusion 'failure', which is no measurement"
check "with a successful 650 s second attempt, that run is the job's time, and its run here and its line are not read, naming its status and conclusion" \
  "$(is "$(over_bar "$work/m5at-failed-second.md" "this run s")|$(over_bar "$work/m5at-failed-second.md" "second run s")|$(over_bar "$work/m5at-failed-second.md" "time s")|$(over_bar "$work/m5at-failed-second.md" "line s")" \
    "$no_this|650.00|650.00|$no_this")"
check "... and the run's lacks name it" \
  "$(is "$(tools col "$work/m5at-failed-second.md" Lacks lack | grep -cxF "$job52: the job is over the bar and its run here has status 'completed' and conclusion 'failure', which is no measurement: cannot read its line" || true)" 1)"

echo "M5at: check rejects a stale unsuccessful-job row when the artifacts contain no such job"
cp "$doc" "$work/m5at-stale.md"
cat >>"$work/m5at-stale.md" <<EOF

### Jobs whose run is no measurement

| attempt | job | status | conclusion |
| --- | --- | --- | --- |
| run 9000000007, attempt 1 | $job52 | completed | failure |
EOF
check_of "$work/m5at-stale.md" "$users" "$work/coherent"
fails_naming "an unsuccessful-job row absent from the artifacts fails check" \
  'Jobs whose run is no measurement'

echo "M5j: a job that database work decides, measured at 500 s, whose remaining 25 s are carried takes no further cost"
cat >"$work/m5j-held.json" <<'EOF'
{"run": 9000000009, "jobs": [
 {"id": 55, "name": "broker-multiprocess / broker-multiprocess", "start": "2026-12-04T10:00:00Z", "seconds": 510,
  "binaries": [{"package": "packages/envoy/cmd/cipherd", "at": 5, "wall": 450,
    "tests": [{"name": "TestB1", "elapsed": 200}, {"name": "TestB2", "at": 210, "elapsed": 200}, {"name": "TestB3", "at": 420, "elapsed": 20}],
    "spans": [{"kind": "create", "key": "storetest.clone", "test": "TestB1", "at": 1, "seconds": 30, "attrs": {"database": "test", "from": "template", "db": "b1"}},
              {"kind": "migrate", "key": "store.migrateThrough", "test": "TestB2", "at": 211, "seconds": 25, "attrs": {"db": "b2"}},
              {"kind": "seed", "key": "legiontest.Write", "test": "TestB3", "at": 421, "seconds": 5, "attrs": {"db": "b3"}}]}]}]}
EOF
tools synth "$work/m5j-held" "$work/m5j-held.json" "$repo"
jq '.run = 9000000010 | .jobs[0].seconds = 500 | .jobs[0].binaries[0].wall = 420' "$work/m5j-held.json" >"$work/m5j-held-after.json"
tools synth "$work/m5j-held-after" "$work/m5j-held-after.json" "$repo"
for into in "$work/m5j-held" "$work/m5j-held-after"; do tools changes "$into" 50 "$tip_a"; done
printf '%s\t%s\t%s\t%s\n' \
  packages/envoy/cmd/cipherd "broker-multiprocess / broker-multiprocess" clones "cut here (C10)" \
  packages/envoy/cmd/cipherd "broker-multiprocess / broker-multiprocess" migrations "carried by #6818 (ACME-7309)" \
  >"$work/m5j-held-dispositions.tsv"
REPORT_RUN=9000000009 report_of "$work/m5j-held" "$work/users-synth.txt" "$work/m5j-held.md" \
  --dispositions "$work/m5j-held-dispositions.tsv" \
  --cut C10 packages/envoy/cmd/cipherd "broker-multiprocess / broker-multiprocess" --before "$work/m5j-held" --after "$work/m5j-held-after"
check "... its kept cut's cost is take, its carried cost carried and its 5 s left as not needed" \
  "$(is "$(tools col "$work/m5j-held.md" "Database costs on broker-multiprocess / broker-multiprocess" "S6 outcome" | tr '\n' '|')" "take|carried part|no cost needed|")"

echo "M5o: tests whose spans explain less than half their elapsed, on every job of a suite over the bar"
cat >"$work/m5o.json" <<'EOF'
{"run": 9000000005, "jobs": [
 {"id": 61, "name": "envoy-go / envoy-go (leg 5)", "start": "2026-12-04T10:00:00Z", "seconds": 912,
  "binaries": [{"package": "packages/envoy/internal/dispatch/store", "at": 5, "wall": 800,
    "tests": [{"name": "TestLongOnLegFive", "elapsed": 40}, {"name": "TestShort", "at": 50, "elapsed": 0.5}],
    "spans": [{"kind": "create", "key": "storetest.clone", "test": "TestLongOnLegFive", "at": 1, "seconds": 2, "attrs": {"database": "test", "from": "template", "db": "o1"}}]}]},
 {"id": 62, "name": "envoy-go / envoy-go (leg 1)", "start": "2026-12-04T10:00:00Z", "seconds": 188,
  "binaries": [{"package": "packages/envoy/internal/dispatch/store", "at": 5, "wall": 150,
    "tests": [{"name": "TestLongOnLegOne", "elapsed": 40}, {"name": "TestExplained", "at": 50, "elapsed": 40}],
    "spans": [{"kind": "create", "key": "storetest.clone", "test": "TestLongOnLegOne", "at": 1, "seconds": 2, "attrs": {"database": "test", "from": "template", "db": "o2"}},
              {"kind": "create", "key": "storetest.clone", "test": "TestExplained", "at": 51, "seconds": 30, "attrs": {"database": "test", "from": "template", "db": "o3"}}]}]}]}
EOF
tools synth "$work/m5o" "$work/m5o.json" "$repo"
REPORT_RUN=9000000005 report_of "$work/m5o" "$work/users-synth.txt" "$work/m5o.md"
listed=$(tools col "$work/m5o.md" "Tests on envoy-go whose spans explain less than half their elapsed" test)
check "a 40 s test with 2 s of spans on the 188 s leg 1 is listed" "$(contains "$listed" '^TestLongOnLegOne$')"
check "... as is one on the 912 s leg 5" "$(contains "$listed" '^TestLongOnLegFive$')"
check "a 40 s test with 30 s of spans is not" "$(lacks "$listed" 'TestExplained')"
check "the test under 1 s is counted" "$(contains "$(cat "$work/m5o.md")" '^And 1 more such tests under 1 s each, 0.50 s in all.$')"
costs_on=$(grep '^### Database costs on' "$work/m5o.md")
check "M5j's dispositions cover a cost on each leg whose chain passes 480 s" "$(contains "$costs_on" 'envoy-go (leg 5)$')"
check "... and none on leg 1, whose chain does not" "$(lacks "$costs_on" 'leg 1')"

echo "M5ak: S6's kinds, lines and stop over the two attempts of run 47502597145 (Appendix B item 9)"
b9="$fixtures/run-47502597145"
mkdir -p "$work/m5ak"
tar -xzf "$b9/attempts.tar.gz" -C "$work/m5ak"
one="$work/m5ak/attempt-1" two="$work/m5ak/attempt-2"
REPORT_RUN=47502597145 report_of "$two" "$b9/users.txt" "$work/m5ak.md" --second "$one" \
  --dispositions "$b9/dispositions.tsv" --detail "$work/m5ak-detail.txt"
tools section "$work/m5ak.md" "Suites over 8 minutes and each cost on them" >"$work/m5ak-suites.md"
check "the S6 tables retain their numeric regression independently of incidental prose" \
  "$(tools same-tables "$fixtures/golden/database-cost-m5ak.md" "$work/m5ak-suites.md")"
check "the run names attempt 1 as its second attempt, with its 105 jobs" \
  "$(is "$(tools cell "$work/m5ak.md" "The run" value "second attempt") $(tools cell "$work/m5ak.md" "The run" value "jobs in the second attempt")" "run 47502597145, attempt 1 105")"
leg3race="daemon-go / daemon-go-race (leg 3)"
# work_of <attempt dir> <job>: the job's work on its jobs page, from its first step's start to its
# last step's end over the steps that were not skipped, in seconds, and `untimed` where one of them
# has no start or no end; span_of: from its own started_at to its own completed_at.
work_of() {
  jq -r --arg n "$2" '.jobs[] | select(.name == $n) | [.steps[] | select(.conclusion != "skipped")] |
    if any(.[]; .started_at == null or .completed_at == null) then "untimed"
    else (map(.completed_at | fromdateiso8601) | max) - (map(.started_at | fromdateiso8601) | min) end' \
    "$1"/jobs-page-*.json
}
span_of() {
  jq -r --arg n "$2" '.jobs[] | select(.name == $n) | (.completed_at | fromdateiso8601) - (.started_at | fromdateiso8601)' "$1"/jobs-page-*.json
}
# slower <job>: the larger of the job's work in the two attempts; spread <job>: its line, the larger
# of 15 s and the difference between them.
slower() { python3 -c 'import sys; print(f"{max(float(sys.argv[1]), float(sys.argv[2])):.2f}")' "$(work_of "$two" "$1")" "$(work_of "$one" "$1")"; }
spread() { python3 -c 'import sys; print(f"{max(15.0, abs(float(sys.argv[1]) - float(sys.argv[2]))):.2f}")' "$(work_of "$two" "$1")" "$(work_of "$one" "$1")"; }
for attempt in 2 1; do
  dir=$([ "$attempt" = 2 ] && echo "$two" || echo "$one")
  job_work=$(work_of "$dir" "$leg3race") job_span=$(span_of "$dir" "$leg3race")
  column=$([ "$attempt" = 2 ] && echo "this run s" || echo "second run s")
  check "$leg3race in attempt $attempt worked $job_work s from its first step's start to its last step's end (its own started_at to completed_at, $job_span s, is not its work)" \
    "$(is "$(tools cell "$work/m5ak.md" "Jobs over the bar" "$column" "$leg3race") $([ "$job_work" != "$job_span" ] && echo apart)" "$job_work.00 apart")"
done
leg3race_line=$(spread "$leg3race")
check "... so its time is the slower, and its line the larger of 15 s and the difference between them" \
  "$(is "$(tools cell "$work/m5ak.md" "Jobs over the bar" "time s" "$leg3race") $(tools cell "$work/m5ak.md" "Jobs over the bar" "line s" "$leg3race")" "$(slower "$leg3race") $leg3race_line")"
check "... as a job that other work holds" \
  "$(is "$(tools cell "$work/m5ak.md" "Jobs over the bar" kind "$leg3race")" "other work holds")"
check "its internal/daemon clones reach its line and are taken" \
  "$(is "$(tools cell "$work/m5ak.md" "Database costs on $leg3race" "S6 outcome" packages/daemon/internal/daemon clones "test database")" take)"
check "... while each part of its migrations is below its run-to-run spread" \
  "$(is "$(tools cell "$work/m5ak.md" "Database costs on $leg3race" "S6 outcome" packages/daemon/internal/daemon migrations "test database")|$(tools cell "$work/m5ak.md" "Database costs on $leg3race" "S6 outcome" packages/daemon/internal/daemon migrations template)" \
    "below the job's run-to-run spread (line $leg3race_line s)|below the job's run-to-run spread (line $leg3race_line s)")"
impossible="envoy-go / envoy-go (race-impossible)"
impossible_s=$(slower "$impossible")
check "$impossible is a job that database work decides, its time the slower of its two works" \
  "$(is "$(tools cell "$work/m5ak.md" "Jobs over the bar" kind "$impossible") $(tools cell "$work/m5ak.md" "Jobs over the bar" "time s" "$impossible")" "database work decides $impossible_s")"
check "... which takes no cost: less what #6073 carries it is within 480 s" \
  "$(is "$(tools col "$work/m5ak.md" "Database costs on $impossible" "S6 outcome" | grep -c '^take$')|$(contains "$(cat "$work/m5ak.md")" "$impossible: the time that decides is .*, $impossible_s s; less the .* s of wall share that open pull requests carry, 4[0-7][0-9]\.[0-9][0-9] s. It is within 480 s: no cost is needed.")" "0|true")"
check "... #6073 carries the part of its API migrations on Open's template and not the corpus template's" \
  "$(is "$(tools cell "$work/m5ak.md" "Database costs on $impossible" "S6 outcome" packages/envoy/internal/dispatch/api migrations template)|$(tools cell "$work/m5ak.md" "Database costs on $impossible" "S6 outcome" packages/envoy/internal/dispatch/api migrations "corpus template")" \
    "carried part|no cost needed")"
parts=()
for part in template "corpus template" "test database"; do
  parts+=("$(tools cell "$work/m5ak.md" "Database costs on $impossible" seconds packages/envoy/internal/dispatch/api migrations "$part" || true)")
done
check "... the three parts of its API migrations summing to the 22.21 s the document gave them whole before the parts" \
  "$(is "$(python3 -c "import sys; print(f'{sum(float(x) for x in sys.argv[1:]):.2f}')" "${parts[@]}")" 22.21)"
leg3="daemon-go / daemon-go (leg 3)"
leg3_s=$(slower "$leg3")
check "$leg3 is a job that database work decides, its time the slower of its two works" \
  "$(is "$(tools cell "$work/m5ak.md" "Jobs over the bar" kind "$leg3") $(tools cell "$work/m5ak.md" "Jobs over the bar" "time s" "$leg3")" "database work decides $leg3_s")"
check "... which takes no cost: less what #7111 carries of internal/admit it is within 480 s" \
  "$(is "$(tools col "$work/m5ak.md" "Database costs on $leg3" "S6 outcome" | grep -c '^take$')|$(tools col "$work/m5ak.md" "Database costs on $leg3" "S6 outcome" package packages/daemon/internal/admit | sort -u)|$(contains "$(cat "$work/m5ak.md")" "$leg3: the time that decides is .*, $leg3_s s; less the .* s of wall share that open pull requests carry, 4[0-7][0-9]\.[0-9][0-9] s. It is within 480 s: no cost is needed.")" \
    "0|carried part|true")"
alone="envoy-go / envoy-go (alone)"
check "$alone is a job that database work decides" \
  "$(is "$(tools cell "$work/m5ak.md" "Jobs over the bar" kind "$alone")" "database work decides")"
check "... and takes its corpus template first" \
  "$(is "$(tools cell "$work/m5ak.md" "Database costs on $alone" "S6 outcome" packages/envoy/internal/dispatch/api templates "corpus template")|$(contains "$(cat "$work/m5ak.md")" "$alone: .* It passes 480 s, so the next cost to take is packages/envoy/internal/dispatch/api templates (corpus template)")" \
    "take|true")"
reader check --doc "$work/m5ak.md" --detail "$work/m5ak-detail.txt" --users "$b9/users.txt" --into "$two" --repo "$tree_b" --second "$one"
# The fixture keeps S6's artifacts and only the skip counter's log. Missing job readings and
# cache restores remain gaps, as do the historical records' missing actual counter windows,
# unknown physical outcomes and unestablished lifetimes. check must name exactly the report's
# recorded evidence gaps, never turn those old records into completed measurements.
m5ak_failures=$(grep '^check: ' <<<"$out" | grep -v '^check: [0-9]* failures$' || true)
m5ak_named=$(grep ': a missing reading' <<<"$m5ak_failures" | sed -n 's/^check: \([^:]*\): .*/\1/p' | LC_ALL=C sort -u)
m5ak_restores=$(grep ': the cache restore of step .*: not read' <<<"$m5ak_failures" | sed -n 's/^check: \([^:]*\): .*/\1/p' | LC_ALL=C sort -u)
m5ak_unkept=$(jq -r '.jobs[] | select(.conclusion != "skipped") | "\(.id)\t\(.name)"' "$two"/jobs-page-*.json |
  while IFS=$'\t' read -r id name; do [ -d "$two/go-test-events-$id" ] || printf '%s\n' "$name"; done | LC_ALL=C sort)
m5ak_unlogged=$(jq -r '.jobs[] | "\(.id)\t\(.name)"' "$two"/jobs-page-*.json |
  while IFS=$'\t' read -r id name; do
    if [ -d "$two/go-test-events-$id" ] && [ ! -f "$two/job-$id.log" ]; then printf '%s\n' "$name"; fi
  done | LC_ALL=C sort)
check "check --second exits 1, naming exactly the report's recorded historical evidence gaps" \
  "$(is "$code|$(consistent_report "$work/m5ak.md")" "1|true")"
fails_naming "historical M5ak evidence still names missing windows, unknown physical counts and request lifetimes" \
  'daemon-go / daemon-go-race \(leg 3\): .*figure counter read windows: .*no actual counter read_start/read_end' \
  'envoy-go-race / envoy-go-race \(leg 4\): .*figure clones from empty: not read: no create outcome' \
  'envoy-go-race / envoy-go-race \(leg 4\): .*figure checkpoints requested: .*successful drop has no established lifetime or absent name'
check "... each missing reading of a job whose artifact the fixture did not keep, daemon-go (leg 2), envoy-go-race (leg 5) and envoy-go-race (leg 6) among them" \
  "$(is "$(LC_ALL=C comm -23 <(printf '%s\n' "$m5ak_named") <(printf '%s\n' "$m5ak_unkept"))|$(contains "$m5ak_named" '^daemon-go / daemon-go (leg 2)$')|$(contains "$m5ak_named" '^envoy-go-race / envoy-go-race (leg 5)$')|$(contains "$m5ak_named" '^envoy-go-race / envoy-go-race (leg 6)$')" \
    "|true|true|true")"
check "... and each unread restore of a kept job whose log the fixture did not keep, $leg3race among them" \
  "$(is "$(LC_ALL=C comm -23 <(printf '%s\n' "$m5ak_restores") <(printf '%s\n' "$m5ak_unlogged"))|$(contains "$m5ak_restores" "^$leg3race\$")" "|true")"
cp -R "$one" "$work/m5ak-one-cut"
tools drop-job "$work/m5ak-one-cut" "$leg3race"
reader check --doc "$work/m5ak.md" --detail "$work/m5ak-detail.txt" --users "$b9/users.txt" --into "$two" --repo "$tree_b" --second "$work/m5ak-one-cut"
fails_naming "with $leg3race taken out of the second attempt, check names it as a job whose line it cannot read" \
  'daemon-go / daemon-go-race \(leg 3\): the job is over the bar and the second attempt holds no run of it: cannot read its line'
reader kept --before "$two" --after "$two" --package packages/envoy/cmd/cipher --job "envoy-go / envoy-go (skip counter)" --repo "$tree_b"
check "kept reads the main tip of the pull-request run from its skip counter's log as GitHub served it" \
  "$(is "$code $(sed -n 1p <<<"$out")" "0 kept: every run of both sides merged its head into main tip $tip_a_sha")"

echo "M5am: a scratch Dispatch's first start is a boot of its own in internal/daemon's row, no migration and no seed (Appendix B item 11)"
c6a_spans="$fixtures/c6a/database-cost/none-44491.jsonl"
tools span-run "$work/m5am" "$c6a_spans" 485
printf 'packages/daemon/internal/daemon\tboth\n' >"$work/users-daemon.txt"
REPORT_RUN=9000000020 report_of "$work/m5am" "$work/users-daemon.txt" "$work/m5am.md"
daemon_row=(packages/daemon/internal/daemon daemon-go)
boot=$(tools span-sum "$work/m5am" migrate "daemon scratch dispatch" -)
gap=$(tools seed-gap "$work/m5am" TestAScratchDispatchsFirstStartIsOneSpanAndARestartIsNone)
check "internal/daemon's row gives the two first starts' $boot s as scratch boot s" \
  "$(is "$(tools cell "$work/m5am.md" "Database cost by package and job" "scratch boot s" "${daemon_row[@]}")" "$boot")"
check "... none of them in its migration seconds, and no test that migrated its own database" \
  "$(is "$(tools cell "$work/m5am.md" "Database cost by package and job" "migration s" "${daemon_row[@]}") $(tools cell "$work/m5am.md" "Database cost by package and job" "tests that migrated their own database" "${daemon_row[@]}")" "0.00 0")"
check "... nor the binary's build between the database's create and the launch, $gap s, in its seed seconds" \
  "$(is "$(tools cell "$work/m5am.md" "Database cost by package and job" "seed s" "${daemon_row[@]}") $([ "$gap" != 0.00 ] && echo gap)" "0.00 gap")"
check "S6 gives the boots their wall share, the largest cost of the job, and takes them" \
  "$(is "$(tools cell "$work/m5am.md" "Database costs on daemon-go / daemon-go-race (leg 3)" "wall share s" packages/daemon/internal/daemon "scratch Dispatch boots" "test database") $(tools cell "$work/m5am.md" "Database costs on daemon-go / daemon-go-race (leg 3)" "S6 outcome" packages/daemon/internal/daemon "scratch Dispatch boots" "test database") $(tools keys "$work/m5am.md" "Database costs on daemon-go / daemon-go-race (leg 3)" 2 | sed -n 1p)" \
    "$boot take packages/daemon/internal/daemon / scratch Dispatch boots")"
check_of "$work/m5am.md" "$work/users-daemon.txt" "$work/m5am"
check "the historical scratch-boot report preserves its explicit evidence gaps" "$(consistent_report "$work/m5am.md")"
cp "$work/m5am.md" "$work/m5am-migrations.md"
tools set-cell "$work/m5am-migrations.md" "Database cost by package and job" "migration s" "$boot" "${daemon_row[@]}"
tools set-cell "$work/m5am-migrations.md" "Database cost by package and job" "scratch boot s" 0.00 "${daemon_row[@]}"
check_of "$work/m5am-migrations.md" "$work/users-daemon.txt" "$work/m5am"
fails_naming "with the boots counted as migrations, check names both figures" \
  "row packages/daemon/internal/daemon / daemon-go: migration s is '$boot' in the document and '0.00'" \
  "row packages/daemon/internal/daemon / daemon-go: scratch boot s is '0.00' in the document and '$boot'"
cp "$work/m5am.md" "$work/m5am-seed.md"
tools set-cell "$work/m5am-seed.md" "Database cost by package and job" "seed s" "$gap" "${daemon_row[@]}"
check_of "$work/m5am-seed.md" "$work/users-daemon.txt" "$work/m5am"
fails_naming "with the build's gap counted as seed time, check names the seed figure" \
  "row packages/daemon/internal/daemon / daemon-go: seed s is '$gap' in the document and '0.00'"

echo "M5al: a clone a template's stock made ahead is one background clone, off the path, and the test's take of it is clone seconds on the path and no create (Appendix B item 10)"
c3a_spans="$fixtures/c3a/database-cost/none-12954.jsonl"
tools span-run "$work/m5al" "$c3a_spans" 485
printf 'packages/daemon/internal/testpg/testdb\tboth\n' >"$work/users-testdb.txt"
REPORT_RUN=9000000020 report_of "$work/m5al" "$work/users-testdb.txt" "$work/m5al.md"
testdb_row=(packages/daemon/internal/testpg/testdb daemon-go)
testdb_cell() { tools cell "$work/m5al.md" "Database cost by package and job" "$1" "${testdb_row[@]}"; }
costs_on="Database costs on daemon-go / daemon-go-race (leg 3)"
read -r inline ahead takes taken spares again on off requested <<<"$(tools stock-figures "$c3a_spans")"
check "the capture holds $ahead databases made ahead, one create each: $taken that tests took and $spares spares that none did" \
  "$(is "$taken $spares $again $((taken + spares))" "2 2 0 $ahead")"
check "testdb's row counts its $inline inline creates as clones from template, and each database made ahead once, as a background clone" \
  "$(is "$(testdb_cell "clones from template") $(testdb_cell "background clones")" "$inline $ahead")"
check "... the $takes takes as no create, their seconds with the inline creates' on the tests' path: $on s in clone s and in the job's clones cost" \
  "$(is "$(testdb_cell "clone s") $(tools cell "$work/m5al.md" "$costs_on" seconds packages/daemon/internal/testpg/testdb clones "test database")" "$on $on")"
check "... and the creates made ahead off it: their $off s in background clone s, and in no cost of the job" \
  "$(is "$(testdb_cell "background clone s") $(tools col "$work/m5al.md" "$costs_on" cost | grep -c '^background clones$')" "$off 0")"
check "the historical unwrapped stock capture has no established server attribution, never a fabricated zero" \
  "$(contains "$(testdb_cell "checkpoints requested")" '^not read:')"
check_of "$work/m5al.md" "$work/users-testdb.txt" "$work/m5al"
check "the historical stock report preserves its explicit evidence gaps" "$(consistent_report "$work/m5al.md")"
cp "$work/m5al.md" "$work/m5al-take.md"
tools set-cell "$work/m5al-take.md" "Database cost by package and job" "clones from template" "$((inline + takes))" "${testdb_row[@]}"
tools set-cell "$work/m5al-take.md" "Database cost by package and job" "checkpoints requested" "$((requested + 2 * takes))" "${testdb_row[@]}"
check_of "$work/m5al-take.md" "$work/users-testdb.txt" "$work/m5al"
fails_naming "with the takes counted as creates, check names both figures" \
  "row packages/daemon/internal/testpg/testdb / daemon-go: clones from template is '$((inline + takes))' in the document and '$inline'" \
  "row packages/daemon/internal/testpg/testdb / daemon-go: checkpoints requested is '$((requested + 2 * takes))' in the document and 'not read:"

echo "M5al: a clone made ahead before its test started explains none of that test's elapsed: the test stays listed with its take's seconds alone"
# TestSlow starts at 10 s, after the producer's 8 s create of its clone ended at 9 s, takes that
# clone in 0.25 s, then does 10 s of work of its own; the clone's background drop comes after it.
cat >"$work/m5al-slow.json" <<'EOF'
{"run": 9000000021, "jobs": [
 {"id": 64, "name": "envoy-go / envoy-go (leg 5)", "start": "2026-12-04T10:00:00Z", "seconds": 912,
  "binaries": [{"package": "packages/envoy/internal/dispatch/store", "at": 5, "wall": 30,
    "tests": [{"name": "TestSlow", "at": 10, "elapsed": 10.5}],
    "spans": [{"kind": "create", "key": "testdb.Template", "at": 1, "seconds": 8,
               "attrs": {"database": "test", "from": "template", "db": "ahead1", "background": true}},
              {"kind": "take", "key": "testdb.Template", "test": "TestSlow", "at": 10.1, "seconds": 0.25,
               "attrs": {"database": "test", "db": "ahead1"}},
              {"kind": "drop", "key": "testdb.Template", "at": 21, "seconds": 0.5,
               "attrs": {"database": "test", "db": "ahead1", "background": true}}]}]}]}
EOF
tools synth "$work/m5al-slow" "$work/m5al-slow.json" "$repo"
REPORT_RUN=9000000021 report_of "$work/m5al-slow" "$work/users-synth.txt" "$work/m5al-slow.md"
slow_listing="Tests on envoy-go whose spans explain less than half their elapsed"
check "TestSlow is listed, its 10.50 s explained by its take's 0.25 s alone, not by the 8 s create made ahead or the drop after it" \
  "$(is "$(tools col "$work/m5al-slow.md" "$slow_listing" "elapsed s" test TestSlow) $(tools col "$work/m5al-slow.md" "$slow_listing" "span s" test TestSlow)" "10.50 0.25")"
slow_cell() { tools cell "$work/m5al-slow.md" "Database cost by package and job" "$1" packages/envoy/internal/dispatch/store envoy-go; }
check "... while the row still counts the create made ahead, its seconds, the take's, the background drop and the database's three checkpoint requests" \
  "$(is "$(slow_cell "background clones") $(slow_cell "background clone s") $(slow_cell "clone s") $(slow_cell "background drops") $(slow_cell "background drop s") $(slow_cell "checkpoints requested")" "1 8.00 0.25 1 0.50 3")"

# ----------------------------------------------------------------------------------- the cuts

echo "M5k: each diagnostic cut keeps its own exact before/after pairing, independently of savings"
# head_of <side>: the head a side's pull request tests, a made-up sha of its name.
head_of() { sha1sum <<<"$1" | cut -c1-40; }
# side <name> <P1 wall> <P2 wall> <P1 wall of the re-run> <P2 wall of the re-run>: two attempts of
# one pull-request run of the side's head (its whole re-run), on main tip 600918f7, each with its
# changes job's log.
side() {
  local name=$1
  for run_n in 1 2; do
    local p1=$2 p2=$3
    if [ "$run_n" = 2 ]; then p1=$4 p2=$5; fi
    jq -n --argjson p1 "$p1" --argjson p2 "$p2" --argjson attempt "$run_n" --arg head "$(head_of "$name")" \
      '{run: 9000000011, attempt: $attempt, head: $head, jobs: [
      {id: 71, name: "envoy-go-race / envoy-go-race (leg 5)", start: "2026-12-04T10:00:00Z", seconds: (300 + $p1 + $p2),
       binaries: [{package: "packages/envoy/internal/dispatch/store", at: 5, wall: $p1, tests: [{name: "TestS", elapsed: 1}]},
                  {package: "packages/envoy/internal/dispatch/store/storetest", at: 10, wall: $p2, tests: [{name: "TestT", elapsed: 1}]}]}]}' \
      >"$work/$name-$run_n.json"
    tools synth "$work/cuts/$name/run-$run_n" "$work/$name-$run_n.json" "$repo"
    tools changes "$work/cuts/$name/run-$run_n" 70 "$tip_a"
  done
}
side h0 100 100 101 99
side h1 80 90 81 90
side h2 80 90 81 90
job71="envoy-go-race / envoy-go-race (leg 5)"
printf 'packages/envoy/internal/dispatch/store\tboth\npackages/envoy/internal/dispatch/store/storetest\tboth\n' >"$work/users-m5k.txt"
m5k_cuts=(--cut A packages/envoy/internal/dispatch/store "$job71" --before "$work/cuts/h0" --after "$work/cuts/h1"
          --cut B packages/envoy/internal/dispatch/store "$job71" --before "$work/cuts/h1" --after "$work/cuts/h2"
          --cut C packages/envoy/internal/dispatch/store/storetest "$job71" --before "$work/cuts/h1" --after "$work/cuts/h2")
REPORT_RUN=9000000011 report_of "$work/cuts/h0/run-1" "$work/users-m5k.txt" "$work/m5k.md" "${m5k_cuts[@]}"
check "cut A keeps its own main tip and all four diagnostic times" \
  "$(is "$(tools keys "$work/m5k.md" Cuts 12 | sed -n 1p)" "A / packages/envoy/internal/dispatch/store / $job71 / $tip_a_sha / 100.03 / 101.03 / 80.03 / 81.03 / 101.03 / 81.03 / 500.00 / 471.00")"
check "the four runs of each cut merged their heads into one main tip, which the table names" \
  "$(is "$(tools col "$work/m5k.md" Cuts "main tip" | tr '\n' '|')" "$tip_a_sha|$tip_a_sha|$tip_a_sha|")"

echo "M5k: check recomputes cut times, main tips and order; a cut without evidence fails"
check_of "$work/m5k.md" "$work/users-m5k.txt" "$work/cuts/h0/run-1" "${m5k_cuts[@]}"
check "check passes the report given each cut's before and after runs" "$(is "$code" 0)"
[ "$code" = 0 ] || head -n 20 <<<"$out" | sed 's/^/    /'
cp "$work/m5k.md" "$work/m5k-time.md"
tools set-cell "$work/m5k-time.md" Cuts "after s" 80.03 A
check_of "$work/m5k-time.md" "$work/users-m5k.txt" "$work/cuts/h0/run-1" "${m5k_cuts[@]}"
fails_naming "cut A's after time written as its faster run, 80.03 s, fails check, naming the slower run's time" \
  "^check: table \"Cuts\", row A: after s is '80.03' in the document and '81.03' from the artifacts\$"
cp "$work/m5k.md" "$work/m5k-tip.md"
tools set-cell "$work/m5k-tip.md" Cuts "main tip" "$tip_b_sha" A
check_of "$work/m5k-tip.md" "$work/users-m5k.txt" "$work/cuts/h0/run-1" "${m5k_cuts[@]}"
fails_naming "cut A's main tip written as another commit fails check, naming the tip its runs merged" \
  "^check: table \"Cuts\", row A: main tip is '$tip_b_sha' in the document and '$tip_a_sha' from the artifacts\$"
cp "$work/m5k.md" "$work/m5k-order.md"
tools swap "$work/m5k-order.md" Cuts 0 1
check_of "$work/m5k-order.md" "$work/users-m5k.txt" "$work/cuts/h0/run-1" "${m5k_cuts[@]}"
fails_naming "cuts A and B swapped fails check" "^check: table \"Cuts\": its rows are out of order from B, where the artifacts put A\$"
check_of "$work/m5k.md" "$work/users-m5k.txt" "$work/cuts/h0/run-1"
fails_naming "with no --cut, check names each cut the document holds as one with no evidence" \
  "^check: table \"Cuts\": the document's cut A has no evidence: check was given no --cut A <package> <job> with its --before and --after runs\$" \
  "^check: table \"Cuts\": the document's cut B has no evidence" "^check: table \"Cuts\": the document's cut C has no evidence"
cp -R "$work/cuts/h1" "$work/cuts/h1-nolog"
rm "$work/cuts/h1-nolog/run-2/job-70.log"
# Cut A with that after side, then cuts B and C as m5k_cuts gives them (after cut A's eight words).
check_of "$work/m5k.md" "$work/users-m5k.txt" "$work/cuts/h0/run-1" \
  --cut A packages/envoy/internal/dispatch/store "$job71" --before "$work/cuts/h0" --after "$work/cuts/h1-nolog" "${m5k_cuts[@]:8}"
refuses_naming "with cut A's after re-run holding no log, check exits 2 naming the cut and that run" \
  "^database_cost.py check: cut A: $work/cuts/h1-nolog/run-2 holds no job log"

echo "M5k: report and check refuse failed, unfinished or incomplete measured jobs before reporting figures"
while read -r consumer side attempt result status conclusion; do
  before="$work/cuts/h0" after="$work/cuts/h1"
  into="$work/cuts/m5k-result-$side-$attempt"
  if [ "$side" = before ]; then
    cp -R "$before" "$into"
    before=$into
  else
    cp -R "$after" "$into"
    after=$into
  fi
  tools job-result "$into/run-$attempt" "$job71" "$result"
  result_cuts=(--cut A packages/envoy/internal/dispatch/store "$job71" --before "$before" --after "$after"
               "${m5k_cuts[@]:8}")
  if [ "$consumer" = report ]; then
    reader report --into "$work/cuts/h0/run-1" --users "$work/users-m5k.txt" --run 9000000011 \
      --repo "$repo" "${result_cuts[@]}"
  else
    check_of "$work/m5k.md" "$work/users-m5k.txt" "$work/cuts/h0/run-1" "${result_cuts[@]}"
  fi
  refuses_naming "$consumer refuses cut A with $side attempt $attempt status $status and conclusion $conclusion" \
    "^database_cost.py $consumer: cut A: its $side side's run 9000000011 attempt $attempt: job envoy-go-race / envoy-go-race \(leg 5\) \(id 71\) has status $status and conclusion $conclusion\."
  if [ "$consumer" = report ]; then
    check "$consumer emits no cut A figure from that job" "$(lacks "$out" '^| A |')"
  fi
done <<'EOF'
report before 1 {"status":"completed","conclusion":"failure"} 'completed' 'failure'
check after 2 {"status":"in_progress","conclusion":"success"} 'in_progress' 'success'
report before 2 {"conclusion":"success"} None 'success'
check after 1 {"status":"completed"} 'completed' None
EOF

REPORT_RUN=9000000011 report_of "$work/cuts/m5k-result-before-1/run-1" "$work/users-m5k.txt" "$work/m5k-failed-diagnostic.md"
check "a diagnostic report without cuts retains the failed job's package elapsed time" \
  "$(is "$(tools col "$work/m5k-failed-diagnostic.md" "Each binary" "elapsed s" package packages/envoy/internal/dispatch/store)" "100.03")"

echo "M5k: a successful measured job qualifies despite a failed workflow and unrelated changes job"
cp -R "$work/cuts/h0" "$work/cuts/m5k-unrelated-before"
cp -R "$work/cuts/h1" "$work/cuts/m5k-unrelated-after"
for side in before after; do
  for attempt in 1 2; do
    into="$work/cuts/m5k-unrelated-$side/run-$attempt"
    tools job-result "$into" changes '{"status":"completed","conclusion":"failure"}'
    jq '.status = "completed" | .conclusion = "failure"' "$into/run.json" >"$work/m5k-failed-run.json"
    cp "$work/m5k-failed-run.json" "$into/run.json"
  done
done
unrelated_cuts=(--cut A packages/envoy/internal/dispatch/store "$job71"
                --before "$work/cuts/m5k-unrelated-before" --after "$work/cuts/m5k-unrelated-after"
                "${m5k_cuts[@]:8}")
REPORT_RUN=9000000011 report_of "$work/cuts/h0/run-1" "$work/users-m5k.txt" "$work/m5k-unrelated.md" "${unrelated_cuts[@]}"
check "report retains exact cut times when only unrelated jobs and workflows failed" \
  "$(is "$(tools keys "$work/m5k-unrelated.md" Cuts 14)" "$(tools keys "$work/m5k.md" Cuts 14)")"
check_of "$work/m5k-unrelated.md" "$work/users-m5k.txt" "$work/cuts/h0/run-1" "${unrelated_cuts[@]}"
check "check accepts those successful measured jobs" "$(is "$code" 0)"

echo "M5k: ordinary diagnosis accepts one attempt a side and retains every supplied source identity"
ordinary_cuts=(--cut A packages/envoy/internal/dispatch/store "$job71"
               --before "$work/cuts/h0/run-1" --after "$work/cuts/h1/run-1" "${m5k_cuts[@]:8}")
REPORT_RUN=9000000011 report_of "$work/cuts/h0/run-1" "$work/users-m5k.txt" "$work/m5k-one.md" "${ordinary_cuts[@]}"
check_of "$work/m5k-one.md" "$work/users-m5k.txt" "$work/cuts/h0/run-1" "${ordinary_cuts[@]}"
check "cut A with one before/after attempt passes as ordinary diagnosis" "$(is "$code" 0)"
mkdir -p "$work/cuts/h1-copies"
cp -R "$work/cuts/h1/run-1" "$work/cuts/h1-copies/run-1"
cp -R "$work/cuts/h1/run-1" "$work/cuts/h1-copies/run-2"
check_of "$work/m5k.md" "$work/users-m5k.txt" "$work/cuts/h0/run-1" \
  --cut A packages/envoy/internal/dispatch/store "$job71" --before "$work/cuts/h0" --after "$work/cuts/h1-copies" "${m5k_cuts[@]:8}"
fails_naming "cut A whose after side is two copies of one attempt fails check, naming the attempt twice" \
  "^check: cut A: its after side holds no two distinct attempts: $work/cuts/h1-copies/run-1 is run 9000000011 attempt 1, $work/cuts/h1-copies/run-2 is run 9000000011 attempt 1\$"
cp -R "$work/cuts/h1" "$work/cuts/h1-mixed"
tools set-head "$work/cuts/h1-mixed/run-2" "$(head_of h2)"
check_of "$work/m5k.md" "$work/users-m5k.txt" "$work/cuts/h0/run-1" \
  --cut A packages/envoy/internal/dispatch/store "$job71" --before "$work/cuts/h0" --after "$work/cuts/h1-mixed" "${m5k_cuts[@]:8}"
fails_naming "cut A whose after side's attempts name two heads fails check, naming each run's head" \
  "^check: cut A: its after side's runs name no one head: $work/cuts/h1-mixed/run-1 $(head_of h1), $work/cuts/h1-mixed/run-2 $(head_of h2)\$"
check "report retains C10's one-attempt diagnosis without inventing second attempts" \
  "$(is "$(tools cell "$work/m5j-held.md" Cuts "before run 2 s" C10)|$(tools cell "$work/m5j-held.md" Cuts "after run 2 s" C10)" "|")"

echo "M5k: a cut whose runs merged their heads into more than one main tip, or one whose tip cannot be read, fails report"
# cut_a <after dir>: report with cut A from H0 to that after side; sets out and code.
cut_a() {
  reader report --into "$work/cuts/h0/run-1" --users "$work/users-m5k.txt" --run 9000000011 --repo "$repo" \
    --cut A packages/envoy/internal/dispatch/store "$job71" --before "$work/cuts/h0" --after "$1"
}
cp -R "$work/cuts/h1" "$work/cuts/h1-later"
for run_n in 1 2; do cp "$tip_b" "$work/cuts/h1-later/run-$run_n/job-70.log"; done
cut_a "$work/cuts/h1-later"
refuses_naming "with both runs of the after side merged on another main tip, report exits 2 naming the cut, each run and both tips" \
  "^database_cost.py report: cut A: the runs name more than one main tip: $work/cuts/h0/run-1 $tip_a_sha, $work/cuts/h0/run-2 $tip_a_sha, $work/cuts/h1-later/run-1 $tip_b_sha, $work/cuts/h1-later/run-2 $tip_b_sha\$"
cp -R "$work/cuts/h1" "$work/cuts/h1-unread"
rm "$work/cuts/h1-unread/run-2/job-70.log"
cut_a "$work/cuts/h1-unread"
refuses_naming "with the after side's re-run holding no log, report exits 2 naming the cut and that run" \
  "^database_cost.py report: cut A: $work/cuts/h1-unread/run-2 holds no job log"
cp "$historical/log-$skips.txt" "$work/cuts/h1-unread/run-2/job-70.log"
cut_a "$work/cuts/h1-unread"
refuses_naming "with the merge group's log there, whose checkout is no merge commit, report exits 2 naming the cut and the run" \
  "^database_cost.py report: cut A: $work/cuts/h1-unread/run-2 holds no job log" 'Merge <head> into <base>'
cp "$tip_a" "$work/cuts/h1-unread/run-2/job-70.log"
cp "$tip_b" "$work/cuts/h1-unread/run-2/job-71.log"
cut_a "$work/cuts/h1-unread"
refuses_naming "with two logs of one run naming two tips, report exits 2 naming the cut, that run and each log's tip" \
  "^database_cost.py report: cut A: the logs of $work/cuts/h1-unread/run-2 name more than one main tip: job-70.log $tip_a_sha, job-71.log $tip_b_sha\$"

echo "M5aw: a cut refuses an attempt whose execution of its package is cached, found no test file or did not build, naming the attempt and the execution"
while read -r how why; do
  into="$work/cuts/h1-$how"
  rm -rf "$into"
  cp -R "$work/cuts/h1" "$into"
  tools mark-execution "$into/run-2/go-test-events-71/synth-1.jsonl" "$envoy/internal/dispatch/store" "$how"
  cut_a "$into"
  refuses_naming "an after re-run whose store execution $why: report refuses cut A, naming the attempt, the job, the execution and why" \
    "cut A: its after side's run 9000000011 attempt 2: job envoy-go-race / envoy-go-race \(leg 5\)" "synth-1\.jsonl" "$why"
done <<'EOF'
cached is cached
no-tests has no test files
failed-build did not build
EOF

echo "M5ax: lost-test evidence is refused independently of timing; a new passing subtest is free"
# ax_side <name> <tests of the first attempt> <tests of the re-run>: as side, two attempts of one
# pull-request run of the side's head on main tip 600918f7, whose store binary ran those tests.
ax_side() {
  local name=$1 run_n tests
  for run_n in 1 2; do
    tests=$2
    if [ "$run_n" = 2 ]; then tests=$3; fi
    jq -n --argjson attempt "$run_n" --arg head "$(head_of "ax-$name")" --argjson tests "$tests" \
      '{run: 9000000031, attempt: $attempt, head: $head, jobs: [
      {id: 71, name: "envoy-go-race / envoy-go-race (leg 5)", start: "2026-12-04T10:00:00Z", seconds: 400,
       binaries: [{package: "packages/envoy/internal/dispatch/store", at: 5, wall: 60, tests: $tests}]}]}' \
      >"$work/ax-$name-$run_n.json"
    tools synth "$work/ax/$name/run-$run_n" "$work/ax-$name-$run_n.json" "$repo"
    tools changes "$work/ax/$name/run-$run_n" 70 "$tip_a"
  done
}
whole='[{"name": "TestS", "elapsed": 1}, {"name": "TestS/one", "at": 0.1, "elapsed": 0.5}]'
lost='[{"name": "TestS", "elapsed": 1}]'
extra='[{"name": "TestS", "elapsed": 1}, {"name": "TestS/one", "at": 0.1, "elapsed": 0.5}, {"name": "TestS/two", "at": 0.2, "elapsed": 0.5}]'
ax_side x0 "$whole" "$whole"
ax_side x1 "$whole" "$lost"
ax_side x2 "$extra" "$extra"
ax_cuts=(--cut X packages/envoy/internal/dispatch/store "$job71" --before "$work/ax/x0" --after "$work/ax/x1"
         --cut Y packages/envoy/internal/dispatch/store "$job71" --before "$work/ax/x0" --after "$work/ax/x2")
REPORT_RUN=9000000031 report_of "$work/ax/x0/run-1" "$work/users-store.txt" "$work/m5ax.md" "${ax_cuts[@]}"
check "X, whose after re-run lost TestS/one, is not a measurement" \
  "$(is "$(tools cell "$work/m5ax.md" Cuts evidence X | cut -d: -f1)" "not a measurement")"
check "Y's new passing subtest remains diagnostic evidence" \
  "$(is "$(tools cell "$work/m5ax.md" Cuts evidence Y)" "diagnostic")"
check_of "$work/m5ax.md" "$work/users-store.txt" "$work/ax/x0/run-1" "${ax_cuts[@]}"
check "check fails on X alone, naming the lost subtest for each before attempt against the after re-run, and no other pair" \
  "$(is "$code|$(only_failures "cut X: .*x0/run-[12] against after .*x1/run-2: .*TestS/one")|$(contains "$out" 'x0/run-1 against after .*x1/run-2')|$(contains "$out" 'x0/run-2 against after .*x1/run-2')" \
    "1|true|true|true")"

echo "M5as: cuts read each attempt directory once, however many name it and however each spells it, load only the jobs they select there, and measure what a load of every job measures"
# counted.py runs the reader's own main with each read_attempt and each Run.load_job logged; with
# COUNTED_ALL_JOBS set, each Run loads every job of its attempt, as the run a document is of does,
# which is the control the selected loads are held to.
cat >"$work/counted.py" <<'EOF'
"""counted.py <reader> <log> <args...>: the reader's main over the args, with each read_attempt call
appended to <log> as `attempt <canonical dir>` and each Run.load_job call as `job <canonical
dir>\t<job name>`. With COUNTED_ALL_JOBS set, each Run loads every job of its attempt."""
import importlib.util
import os
import sys

sys.dont_write_bytecode = True
spec = importlib.util.spec_from_file_location("database_cost", sys.argv[1])
reader = importlib.util.module_from_spec(spec)
spec.loader.exec_module(reader)
log = open(sys.argv[2], "a", encoding="utf-8")
read_attempt, load_job, init = reader.read_attempt, reader.Run.load_job, reader.Run.__init__


def counted_attempt(directory, repo):
    log.write(f"attempt {directory.resolve()}\n")
    return read_attempt(directory, repo)


def counted_job(run, job):
    log.write(f"job {run.into.resolve()}\t{job.name}\n")
    return load_job(run, job)


def every_job(run, into, repo, users, selected=None):
    init(run, into, repo, users)


reader.read_attempt = counted_attempt
reader.Run.load_job = counted_job
if os.environ.get("COUNTED_ALL_JOBS"):
    reader.Run.__init__ = every_job
code = reader.main(sys.argv[3:])
log.close()
sys.exit(code)
EOF
# m5as_run <name> <leg 5's store wall> <leg 4's store wall>: one pull-request run of the name's head
# on main tip 600918f7, with its changes job's log, holding leg 5 and leg 4 of envoy-go-race, which
# the cuts below measure, and envoy-go's leg 1, which no cut selects.
m5as_run() {
  jq -n --argjson p5 "$2" --argjson p4 "$3" --arg head "$(head_of "m5as-$1")" '
    def job($id; $name; $wall): {id: $id, name: $name, start: "2026-12-04T10:00:00Z", seconds: (300 + $wall),
      binaries: [{package: "packages/envoy/internal/dispatch/store", at: 5, wall: $wall, tests: [{name: "TestS", elapsed: 1}]}]};
    {run: 9000000025, head: $head, jobs: [job(71; "envoy-go-race / envoy-go-race (leg 5)"; $p5),
                                          job(72; "envoy-go-race / envoy-go-race (leg 4)"; $p4),
                                          job(73; "envoy-go / envoy-go (leg 1)"; 30)]}' >"$work/m5as-$1.json"
  tools synth "$work/m5as/$1" "$work/m5as-$1.json" "$repo"
  tools changes "$work/m5as/$1" 70 "$tip_a"
}
m5as_run s0 100 60
m5as_run s1 80 50
m5as_run s2 80 55
job72="envoy-go-race / envoy-go-race (leg 4)"
# s1 is in all three cuts, B spelling it through s2; s2 is in B and C, which select two jobs there.
m5as_cuts=(--cut A packages/envoy/internal/dispatch/store "$job71" --before "$work/m5as/s0" --after "$work/m5as/s1"
           --cut B packages/envoy/internal/dispatch/store "$job71" --before "$work/m5as/s2/../s1" --after "$work/m5as/s2"
           --cut C packages/envoy/internal/dispatch/store "$job72" --before "$work/m5as/s1" --after "$work/m5as/s2")
# m5as_report <name> [NAME=value...]: report of the cuts through counted.py, under those variables,
# into $work/m5as-<name>.md, its log $work/m5as-<name>.log; sets code.
m5as_report() {
  set +e
  (cd "$repo" && env "${@:2}" PYTHONDONTWRITEBYTECODE=1 python3 "$work/counted.py" "$reader" "$work/m5as-$1.log" \
    report --into "$work/cuts/h0/run-1" --users "$work/users-m5k.txt" --run 9000000011 --repo "$repo" "${m5as_cuts[@]}") \
    >"$work/m5as-$1.md" 2>"$work/m5as-$1.err"
  code=$?
  set -e
}
m5as_real=$(cd "$work/m5as" && pwd -P)
# m5as_loads <log name> <run>: the jobs the run's Run loaded, sorted, each followed by `|`.
m5as_loads() { { grep -F "job $m5as_real/$2"$'\t' "$work/m5as-$1.log" || true; } | cut -f2 | LC_ALL=C sort | tr '\n' '|'; }
m5as_report selected
check "report measures the three cuts" "$(is "$code" 0)"
[ "$code" = 0 ] || head -n 20 "$work/m5as-selected.err" | sed 's/^/    /'
for run_n in s0 s1 s2; do
  check "$run_n is read once" "$(is "$(grep -cxF "attempt $m5as_real/$run_n" "$work/m5as-selected.log" || true)" 1)"
done
check "s0, in cut A alone, loads leg 5 alone" "$(is "$(m5as_loads selected s0)" "$job71|")"
check "s1 and s2 load the two jobs their cuts select, and neither the changes job nor envoy-go's leg 1" \
  "$(is "$(m5as_loads selected s1)/$(m5as_loads selected s2)" "$job72|$job71|/$job72|$job71|")"
m5as_report whole COUNTED_ALL_JOBS=1
check "report measures the same cuts with every job of each run loaded" "$(is "$code" 0)"
check "... which loads s1's changes job and envoy-go's leg 1 too" \
  "$(is "$(m5as_loads whole s1)" "changes|envoy-go / envoy-go (leg 1)|$job72|$job71|")"
check "... and gives each cut the same exact times, tips and evidence status" \
  "$(is "$(tools keys "$work/m5as-whole.md" Cuts 14)" "$(tools keys "$work/m5as-selected.md" Cuts 14)")"

echo "whole-suite evidence: every affected job, exact attempts and whole populations; no timing grants merge permission"
# trial_side <name> <leg 5 s> <leg 4 s> <store wall>: as side, two attempts of one pull-request run
# of the side's head on main tip 600918f7, whose envoy-go-race legs 5 and 4 both run
# internal/dispatch/store, and whose envoy-go leg 1 runs none and has a log of its own, as a job
# whose cache restore collect read has. Each job's own started_at is before its first step and its
# completed_at after its last (the legs' by 40 s and 30 s, leg 1's by 600 s each): the wait and the
# delay a work time leaves out. A leg's seconds may hold a fraction (tools.py stamp).
trial_side() {
  local name=$1 run_n
  for run_n in 1 2; do
    jq -n --argjson attempt "$run_n" --arg head "$(head_of "trial-$name")" --argjson a "$2" --argjson b "$3" --argjson wall "$4" '
      def leg($id; $name; $seconds): {id: $id, name: $name, start: "2026-12-04T10:00:00Z", seconds: $seconds,
        wait: 40, linger: 30, binaries: [{package: "packages/envoy/internal/dispatch/store", at: 5, wall: $wall,
                                         tests: [{name: "TestS", elapsed: 1}]}]};
      {run: 9000000041, attempt: $attempt, head: $head, jobs: [
        leg(71; "envoy-go-race / envoy-go-race (leg 5)"; $a), leg(72; "envoy-go-race / envoy-go-race (leg 4)"; $b),
        {id: 73, name: "envoy-go / envoy-go (leg 1)", start: "2026-12-04T10:00:00Z", seconds: 30, wait: 600, linger: 600}]}' \
      >"$work/trial-$name-$run_n.json"
    tools synth "$work/trial/$name/run-$run_n" "$work/trial-$name-$run_n.json" "$repo"
    tools changes "$work/trial/$name/run-$run_n" 70 "$tip_a"
    cp "$tip_a" "$work/trial/$name/run-$run_n/job-73.log"
  done
}
trial_side t0 470 300 100
trial_side t1 485 200 80
trial_side t2 475 200 80
trial_side slower 700 400 120
leg4_job="envoy-go-race / envoy-go-race (leg 4)"
trials="Whole-suite trials"
trial_cuts=(--cut T packages/envoy/internal/dispatch/store "$job71" --before "$work/trial/t0" --after "$work/trial/t1" --trial T
            --cut O packages/envoy/internal/dispatch/store "$job71" --before "$work/trial/t0" --after "$work/trial/t1"
            --cut K packages/envoy/internal/dispatch/store "$job71" --before "$work/trial/t0" --after "$work/trial/t2" --trial K
            --cut D packages/envoy/internal/dispatch/store "$job71" --before "$work/trial/t0" --after "$work/trial/slower" --trial D)
REPORT_RUN=9000000041 report_of "$work/trial/t0/run-1" "$work/users-store.txt" "$work/m5bn.md" "${trial_cuts[@]}"
# trial_cell <column> <cut> <job> [doc]: that cell of the whole-suite trials' table.
trial_cell() { tools cell "${4:-$work/m5bn.md}" "$trials" "$1" "$2" "$3"; }
check "T retains both affected jobs and their diagnostic sum" \
  "$(is "$(trial_cell "after less before s" T "$job71")|$(trial_cell "after less before s" T "$leg4_job")|$(trial_cell "after less before s" T "every affected job")" \
    "15.00|-100.00|-85.00")"
check "... each a work time from the first step's start to the last step's end, 470 s, where leg 5's own started_at and completed_at span 540 s; the cut's job time is the same work time" \
  "$(is "$(trial_cell "before run 1 s" T "$job71")|$(tools cell "$work/m5bn.md" Cuts "job before s" T)" "470.00|470.00")"
check_of "$work/m5bn.md" "$work/users-store.txt" "$work/trial/t0/run-1" "${trial_cuts[@]}"
check "check measures the trials again and passes them" "$(is "$code" 0)"
check "a slower trial with a positive sum and new bar crossings still supplies diagnostic evidence, not a keep verdict" \
  "$(is "$(tools cell "$work/m5bn.md" Cuts evidence D)|$(trial_cell "after less before s" D "every affected job")" "diagnostic|330.00")"
[ "$code" = 0 ] || head -n 20 <<<"$out" | sed 's/^/    /'
# trial_m <after side> [before side]: report with the one whole-suite trial M; sets out and code.
trial_m() {
  reader report --into "$work/trial/t0/run-1" --users "$work/users-store.txt" --run 9000000041 --repo "$repo" \
    --cut M packages/envoy/internal/dispatch/store "$job71" --before "${2:-$work/trial/t0}" --after "$1" --trial M
}
trial_m "$work/trial/t1" "$work/trial/t0/run-1"
refuses_naming "a trial whose before side is one run refuses: each affected job needs its second run" \
  "cut M: " "before side holds 1"
rm -rf "$work/trial/t1-lost" "$work/trial/t1-untimed"
cp -R "$work/trial/t1" "$work/trial/t1-lost"
tools drop-job "$work/trial/t1-lost/run-2" "$leg4_job"
trial_m "$work/trial/t1-lost"
refuses_naming "a trial whose after side's re-run holds no run of leg 4, which the other runs show the trial affects, refuses, naming the run and the job" \
  "cut M: its after side's run 9000000041 attempt 2: " "envoy-go-race / envoy-go-race \(leg 4\)"
# Leg 4, affected but not the cut's own job, ran on the before side's re-run and its artifact is
# gone there (on the page, not collected): it stays an affected job, and the trial refuses rather
# than sum it from its work alone, or leave it out.
rm -rf "$work/trial/t0-unseen"
cp -R "$work/trial/t0" "$work/trial/t0-unseen"
rm -r "$work/trial/t0-unseen/run-2/go-test-events-72"
trial_m "$work/trial/t1" "$work/trial/t0-unseen"
refuses_naming "a trial whose before side's re-run holds leg 4's run and none of its go test events refuses, naming the run, the job and a missing reading" \
  "cut M: its before side's run 9000000041 attempt 2: job envoy-go-race / envoy-go-race \(leg 4\)" "missing reading"
# Workflow expectations, not another attempt's events, must reveal an affected job whose evidence
# is missing everywhere. Job 99 runs a different listed package from the representative job; job
# 100 expects only an unlisted package and has no events, so its lacks must stay unrelated.
expected_tree="$work/trial-expected-tree"
cp -R "$tree_a" "$expected_tree"
cat >"$expected_tree/.github/workflows/ci.yaml" <<'EOF'
jobs:
  changes:
    runs-on: ubuntu-latest
    steps: []
  envoy-go-race:
    uses: ./.github/workflows/ci-job-envoy-go-race.yaml
  omitted:
    runs-on: ubuntu-latest
    steps:
      - name: Run listed package
        working-directory: packages/envoy
        run: gotestsum --jsonfile "$RUNNER_TEMP/go-test-events/omitted.jsonl" --format standard-quiet --raw-command -- go test -json ./internal/dispatch/api
  unrelated:
    runs-on: ubuntu-latest
    steps:
      - name: Run unlisted package
        working-directory: packages/envoy
        run: gotestsum --jsonfile "$RUNNER_TEMP/go-test-events/unrelated.jsonl" --format standard-quiet --raw-command -- go test -json ./not-listed
EOF
cp "$work/users-store.txt" "$work/users-trial-expected.txt"
printf 'packages/envoy/internal/dispatch/api\tname\n' >>"$work/users-trial-expected.txt"
expected_runs="$work/trial/expected-complete"
for side in before after; do
  source_side=t0
  [ "$side" = before ] || source_side=t2
  for attempt in 1 2; do
    into="$expected_runs/$side/run-$attempt"
    jq '.jobs += [
      {id: 99, name: "omitted", start: "2026-12-04T10:00:00Z", seconds: 100,
       binaries: [{package: "packages/envoy/internal/dispatch/api", at: 5, wall: 50,
                   tests: [{name: "TestExpected", elapsed: 1}]}]},
      {id: 100, name: "unrelated", start: "2026-12-04T10:00:00Z", seconds: 30}]' \
      "$work/trial-$source_side-$attempt.json" >"$work/trial-expected.json"
    tools synth "$into" "$work/trial-expected.json" "$expected_tree"
    mv "$into/go-test-events-99/synth-1.jsonl" "$into/go-test-events-99/omitted.jsonl"
    mkdir -p "$into/go-test-events-100"
    jq '.jobs[] |= (if .id == 99 or .id == 100 then
      .steps = [{name: (if .id == 99 then "Run listed package" else "Run unlisted package" end),
                 number: 1, status: "completed", conclusion: "success",
                 started_at: .steps[0].started_at, completed_at: .steps[-1].completed_at}]
      else . end)' "$into/jobs-page-1.json" >"$work/trial-expected-page.json"
    cp "$work/trial-expected-page.json" "$into/jobs-page-1.json"
    tools changes "$into" 70 "$tip_a"
  done
done
expected_cut=(--cut U packages/envoy/internal/dispatch/store "$job71"
              --before "$expected_runs/before" --after "$expected_runs/after")
REPORT_RUN=9000000041 report_of "$work/trial/t0/run-1" "$work/users-trial-expected.txt" "$work/m5bn-expected.md" \
  --repo "$expected_tree" "${expected_cut[@]}" --trial U
check "a complete listed job and an unrelated job with missing events remain diagnostic evidence" \
  "$(is "$(tools cell "$work/m5bn-expected.md" Cuts evidence U)" diagnostic)"
for shape in empty-artifact empty-file; do
  missing_runs="$work/trial/expected-$shape"
  cp -R "$expected_runs" "$missing_runs"
  for side in before after; do
    for attempt in 1 2; do
      artifact="$missing_runs/$side/run-$attempt/go-test-events-99"
      rm -r "$artifact"
      mkdir -p "$artifact"
      [ "$shape" != empty-file ] || : >"$artifact/omitted.jsonl"
    done
  done
  missing_cut=(--cut U packages/envoy/internal/dispatch/store "$job71"
               --before "$missing_runs/before" --after "$missing_runs/after")
  reader report --into "$work/trial/t0/run-1" --users "$work/users-trial-expected.txt" --run 9000000041 \
    --repo "$expected_tree" "${missing_cut[@]}" --trial U
  refuses_naming "whole-suite evidence: $shape everywhere cannot hide the other listed job" \
    "cut U: its before side's run 9000000041 attempt 1: job omitted" 'omitted\.jsonl' '\./internal/dispatch/api'
  reader check --doc "$work/m5bn-expected.md" --into "$work/trial/t0/run-1" --users "$work/users-trial-expected.txt" \
    --repo "$expected_tree" "${missing_cut[@]}" --trial U
  refuses_naming "whole-suite evidence: check also refuses $shape in every attempt" \
    "cut U: its before side's run 9000000041 attempt 1: job omitted" 'omitted\.jsonl' '\./internal/dispatch/api'
  REPORT_RUN=9000000041 report_of "$work/trial/t0/run-1" "$work/users-trial-expected.txt" "$work/m5bn-isolated-$shape.md" \
    --repo "$expected_tree" "${missing_cut[@]}"
  check "an ordinary comparison still reads only its selected job despite $shape elsewhere" \
    "$(is "$(tools cell "$work/m5bn-isolated-$shape.md" Cuts evidence U)" diagnostic)"
done
# Each shape takes times from leg 4's steps that ran on the after side's re-run: from every one,
# the first step's start alone, or the last step's end alone. The other steps keep theirs (and the
# skipped step has none, as on every synthetic page), so a reader that timed the job from the steps
# left would read a shorter work than the job did.
untimed_shapes=('.steps[] |= del(.started_at, .completed_at)' '.steps[0] |= del(.started_at)' '.steps[-1] |= del(.completed_at)')
for shape in "${untimed_shapes[@]}"; do
  rm -rf "$work/trial/t1-untimed"
  cp -R "$work/trial/t1" "$work/trial/t1-untimed"
  jq -c "(.jobs[] | select(.id == 72)) |= ($shape)" \
    "$work/trial/t1/run-2/jobs-page-1.json" >"$work/trial/t1-untimed/run-2/jobs-page-1.json"
  trial_m "$work/trial/t1-untimed"
  refuses_naming "a trial over a re-run whose jobs page takes $shape of leg 4 refuses, taking no time from its other steps or its own started_at" \
    "cut M: its after side's run 9000000041 attempt 2: job envoy-go-race / envoy-go-race \(leg 4\)" "no start or no end"
done
set +e
(cd "$repo" && PYTHONDONTWRITEBYTECODE=1 python3 "$work/counted.py" "$reader" "$work/m5bn-loads.log" \
  report --into "$work/trial/t0/run-1" --users "$work/users-store.txt" --run 9000000041 --repo "$repo" \
  --cut T packages/envoy/internal/dispatch/store "$job71" --before "$work/trial/t0" --after "$work/trial/t1" --trial T) \
  >"$work/m5bn-loads.md" 2>&1
code=$?
set -e
trial_real=$(cd "$work/trial" && pwd -P)
check "the trial's runs are loaded whole, so leg 4, which only the events show the trial affects, is loaded in each after run" \
  "$(is "$code|$(grep -F "job $trial_real/t1/" "$work/m5bn-loads.log" | grep -cF "$leg4_job")" "0|2")"

echo "M5bm: each run of a cut gives its event and head, its measured job's workload and the tests and subtests it ran, and, for a whole re-run, the runner-minutes of the jobs no cut reads there, by their work time; a document whose method names another event fails check"
attempts="The attempts of the cuts"
measured="The measured jobs of the cuts"
check "Y's after side ran 1 test and 2 subtests of the package, its before side 1 test and 1 subtest" \
  "$(is "$(tools cell "$work/m5ax.md" "$measured" tests Y after "run 9000000031 attempt 1" "$job71")|$(tools cell "$work/m5ax.md" "$measured" subtests Y after "run 9000000031 attempt 1" "$job71")|$(tools cell "$work/m5ax.md" "$measured" subtests Y before "run 9000000031 attempt 2" "$job71")" \
    "1|2|1")"
check "T's re-runs ran envoy-go's leg 1, which no cut reads there though the run holds its log: 30 s of work, 0.50 runner-minutes, not the 1230 s its own started_at and completed_at span; a first attempt is no re-run" \
  "$(is "$(tools cell "$work/m5bn.md" "$attempts" "re-run jobs no cut reads" T before "run 9000000041 attempt 2")|$(tools cell "$work/m5bn.md" "$attempts" "their runner minutes" T before "run 9000000041 attempt 2")|$(tools cell "$work/m5bn.md" "$attempts" "re-run jobs no cut reads" T before "run 9000000041 attempt 1")" \
    "1|0.50|not a re-run")"
check "C9's re-runs ran dispatch-memory's and dispatch-multiprocess's jobs, 485 s and 600 s of work: 18.08 runner-minutes" \
  "$(is "$(tools cell "$work/m5j.md" "$attempts" "re-run jobs no cut reads" C9 before "run 9000000003 attempt 2")|$(tools cell "$work/m5j.md" "$attempts" "their runner minutes" C9 before "run 9000000003 attempt 2")" \
    "2|18.08")"
check "... each run's event, from its run.json, and head, from its measured job" \
  "$(is "$(tools cell "$work/m5bn.md" "$attempts" event T after "run 9000000041 attempt 1")|$(tools cell "$work/m5bn.md" "$attempts" "head SHA" T after "run 9000000041 attempt 1")" \
    "pull_request|$(head_of trial-t1)")"
check "... and the measured job's cache restore, which the jobs page shows did not run" \
  "$(is "$(tools cell "$work/m5bn.md" "Cache restores of the cuts' measured jobs" outcome T after "run 9000000041 attempt 1" "$job71" actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9)" "did not run")"
for shape in "${untimed_shapes[@]}"; do
  rm -rf "$work/trial/t2-untimed"
  cp -R "$work/trial/t2" "$work/trial/t2-untimed"
  jq -c "(.jobs[] | select(.id == 73)) |= ($shape)" \
    "$work/trial/t2/run-2/jobs-page-1.json" >"$work/trial/t2-untimed/run-2/jobs-page-1.json"
  untimed_cut=(--cut K packages/envoy/internal/dispatch/store "$job71" --before "$work/trial/t0" --after "$work/trial/t2-untimed" --trial K)
  REPORT_RUN=9000000041 report_of "$work/trial/t0/run-1" "$work/users-store.txt" "$work/m5bm-untimed.md" "${untimed_cut[@]}"
  check "a re-run job whose jobs page takes $shape is not read, never timed by its other steps or its own started_at" \
    "$(contains "$(tools cell "$work/m5bm-untimed.md" "$attempts" "their runner minutes" K after "run 9000000041 attempt 2")" \
      '^not read: envoy-go / envoy-go (leg 1): .*no start or no end')"
  check_of "$work/m5bm-untimed.md" "$work/users-store.txt" "$work/trial/t0/run-1" "${untimed_cut[@]}"
  check "... a gap check names, of that run and that job" \
    "$(is "$code|$(only_failures 'cut K: its after side.s run 9000000041 attempt 2: .*envoy-go / envoy-go \(leg 1\): .*not read')" "1|true")"
  # The run's own document times the same job for its suite's chain (Model.bar): it is in no chain,
  # a lack check names, never the time of the steps left.
  REPORT_RUN=9000000041 report_of "$work/trial/t2-untimed/run-2" "$work/users-store.txt" "$work/m5bm-untimed-run.md"
  check_of "$work/m5bm-untimed-run.md" "$work/users-store.txt" "$work/trial/t2-untimed/run-2"
  check "... and the run's own check names leg 1 as in no chain, with no start or no end of a step" \
    "$(is "$code|$(contains "$out" '^check: envoy-go / envoy-go (leg 1): .*no start or no end.*in no chain')" "1|true")"
done
cp "$doc" "$work/m5bm-event.md"
tools set-cell "$work/m5bm-event.md" "The run" value pull_request event
check_of "$work/m5bm-event.md" "$users" "$work/coherent"
check "a document whose method names a pull_request event for the merge group's run fails check on that row alone" \
  "$(is "$code|$(only_failures 'table "The run", row event: ')" "1|true")"
cp "$work/m5bn.md" "$work/m5bm-attempt-event.md"
tools set-cell "$work/m5bm-attempt-event.md" "$attempts" event merge_group T after "run 9000000041 attempt 2"
check_of "$work/m5bm-attempt-event.md" "$work/users-store.txt" "$work/trial/t0/run-1" "${trial_cuts[@]}"
check "... and so does one whose cut's run names another event, on that row alone" \
  "$(is "$code|$(only_failures 'table "The attempts of the cuts", row T / after / run 9000000041 attempt 2: event ')" "1|true")"
for event in pull_request merge_group; do
  jq -n --arg event "$event" '{run: 9000000043, event: $event, jobs: [
    {id: 81, name: "daemon-go / daemon-go (leg 1)", start: "2026-12-04T10:00:00Z", seconds: 100,
     binaries: [{package: "packages/envoy/internal/dispatch/store", at: 5, wall: 10, tests: [{name: "TestA", elapsed: 1}]}]},
    {id: 82, name: "daemon-go / daemon-go-race (leg 1)", start: "2026-12-04T10:00:00Z", seconds: 100,
     binaries: [{package: "packages/envoy/internal/dispatch/store", at: 5, wall: 10, tests: [{name: "TestB", elapsed: 1}]}]}]}' \
    >"$work/m5bm-workload-$event.json"
  tools synth "$work/m5bm-workload-$event" "$work/m5bm-workload-$event.json" "$repo"
  REPORT_RUN=9000000043 report_of "$work/m5bm-workload-$event" "$work/users-store.txt" "$work/m5bm-workload-$event.md"
done
workload_of() { tools cell "$work/m5bm-workload-$1.md" "The workload each job's workflow gives it" value "$2" "$3"; }
check "on a pull request daemon-go's legs take 2000 fuzz iterations and daemon-go-race's 8 kept-property seeds, from their workflow" \
  "$(is "$(workload_of pull_request "daemon-go / daemon-go (leg 1)" LEGION_RUN_FUZZ_ITERS)|$(workload_of pull_request "daemon-go / daemon-go-race (leg 1)" LEGION_KEPT_PROPERTY_RUNS)" "2000|8")"
check "... and in a merge group unset, the Go source's own counts" \
  "$(is "$(workload_of merge_group "daemon-go / daemon-go (leg 1)" LEGION_RUN_FUZZ_ITERS | cut -d: -f1)|$(workload_of merge_group "daemon-go / daemon-go-race (leg 1)" LEGION_KEPT_PROPERTY_RUNS | cut -d: -f1)" \
    "unset|unset")"

echo "M5ap: a WAL trial lists each side's job and binary logs, and check holds each run to them; a cut over runs from before the readings is measured as before"
# wal_side <name> <service before> <binary before> <binary after> <service after>: as side, two
# attempts of one pull-request run of the side's head on main tip 600918f7, whose store binary read
# its server's WAL position before and after it and whose job read its own service before and after
# its tests. A position of - is one no reader took, as in a run from before the readers took it.
wal_side() {
  local name=$1
  for run_n in 1 2; do
    jq -n --argjson attempt "$run_n" --arg head "$(head_of "$name")" --arg sb "$2" --arg bb "$3" --arg ba "$4" --arg sa "$5" '
      def reading($counters; $lsn): if $lsn == "-" then $counters else $counters + [{wal_insert_lsn: $lsn}] end;
      def service($lsn): [{var: "DISPATCH_TEST_DATABASE_URL", instance_id: "cccccccccccc", wal_insert_lsn: $lsn}];
      {run: 9000000012, attempt: $attempt, head: $head, jobs: [
      ({id: 71, name: "envoy-go-race / envoy-go-race (leg 5)", start: "2026-12-04T10:00:00Z", seconds: 400,
        binaries: [{package: "packages/envoy/internal/dispatch/store", at: 5, wall: 60, server: "cccccccccccc",
                    readings: [reading([0, 0, 0, 0]; $bb), reading([2, 2, 0, 0]; $ba)], tests: [{name: "TestS", elapsed: 1}]}]}
       + (if $sb == "-" then {} else {service: {before: service($sb), after: service($sa)}} end))]}' \
      >"$work/wal-$name-$run_n.json"
    tools synth "$work/wal/$name/run-$run_n" "$work/wal-$name-$run_n.json" "$repo"
    tools changes "$work/wal/$name/run-$run_n" 70 "$tip_a"
  done
}
wal_side w0 0/F00000 0/1000000 0/1800000 0/2000000
wal_side w1 0/F00000 0/1000000 0/1100000 0/1200000
wal_side wold - - - -
wal_cut=(--cut W packages/envoy/internal/dispatch/store "$job71" --before "$work/wal/w0" --after "$work/wal/w1" --wal-trial W)
REPORT_RUN=9000000012 report_of "$work/wal/w0/run-1" "$work/users-store.txt" "$work/m5ap.md" "${wal_cut[@]}"
check "each run's job figure is its own service's log over its tests: 17825792 bytes on both runs before, 3145728 on both after" \
  "$(is "$(tools col "$work/m5ap.md" "WAL trial job totals" "WAL bytes" | tr '\n' '|')" "17825792|17825792|3145728|3145728|")"
check "... and each run's store binary shows its server's log during its window, 8388608 and 1048576 bytes, with no other binary on that server" \
  "$(is "$(tools col "$work/m5ap.md" "WAL trial binary windows" "server WAL bytes" | tr '\n' '|')/$(tools col "$work/m5ap.md" "WAL trial binary windows" "other binaries on the server" | tr '\n' '|')" \
    "8388608|8388608|1048576|1048576|/0|0|0|0|")"
check_of "$work/m5ap.md" "$work/users-store.txt" "$work/wal/w0/run-1" "${wal_cut[@]}"
check "check passes the trial, whose runs hold each log" "$(is "$code" 0)"
[ "$code" = 0 ] || head -n 20 <<<"$out" | sed 's/^/    /'
cp -R "$work/wal/w1" "$work/wal/w1-gap"
rm "$work/wal/w1-gap/run-2/go-test-events-71/pg-service/after.json"
check_of "$work/m5ap.md" "$work/users-store.txt" "$work/wal/w0/run-1" \
  --cut W packages/envoy/internal/dispatch/store "$job71" --before "$work/wal/w0" --after "$work/wal/w1-gap" --wal-trial W
fails_naming "with the after side's re-run holding no reading after its tests, check fails naming the side, the run and the job" \
  "^check: cut W: its after side's run 9000000012 attempt 2 lacks the own service log of envoy-go-race / envoy-go-race \(leg 5\): not read: the artifact holds no pg-service/after.json\$"
old_cut=(--cut O packages/envoy/internal/dispatch/store "$job71" --before "$work/wal/wold" --after "$work/wal/w1")
REPORT_RUN=9000000012 report_of "$work/wal/w0/run-1" "$work/users-store.txt" "$work/m5ap-old.md" "${old_cut[@]}"
check_of "$work/m5ap-old.md" "$work/users-store.txt" "$work/wal/w0/run-1" "${old_cut[@]}"
check "a cut whose before side is from before the readings, named by no --wal-trial, is measured and checked as before" "$(is "$code" 0)"
[ "$code" = 0 ] || head -n 20 <<<"$out" | sed 's/^/    /'
check_of "$work/m5ap-old.md" "$work/users-store.txt" "$work/wal/w0/run-1" "${old_cut[@]}" --wal-trial O
fails_naming "the same cut as a WAL trial fails check, naming the old side's job reading and binary window, neither read as 0" \
  "^check: cut O: its before side's run 9000000012 attempt 1 lacks the own service log of envoy-go-race / envoy-go-race \(leg 5\): not read: the artifact holds no pg-service/before.json\$" \
  "^check: cut O: its before side's run 9000000012 attempt 1 lacks the server log of binary [0-9]+-[0-9]+ on service DISPATCH_TEST_DATABASE_URL cccccccccccc: not read: no WAL position in its readings\$"
reader report --into "$work/wal/w0/run-1" --users "$work/users-store.txt" --run 9000000012 --repo "$repo" "${old_cut[@]}" --wal-trial X
refuses_naming "a --wal-trial that names no --cut is a usage error" "^database_cost.py report: --wal-trial names no --cut: X\$"

echo "M5ap: a job with no workflow-owned Postgres service needs no service log, but all fourteen database windows per attempt still need their WAL readings"
# Keep the two-attempt sides' real binary readings, but give pi-legion fourteen non-overlapping
# workflow-package windows per attempt and no fictitious pg-service readings.
for side in w0 w1; do
  for run_n in 1 2; do
    jq '.jobs[0] |= (.name = "pi-legion / pi-legion" | .seconds = 1400 | del(.service) |
        .binaries = [range(14) as $window | .binaries[0] |
          .package = "packages/daemon/internal/workflow" | .at = (5 + 70 * $window) |
          .tests = [{name: "TestRigWorld", elapsed: 1}]])' \
      "$work/wal-$side-$run_n.json" >"$work/wal-no-service-$side-$run_n.json"
    tools synth "$work/wal/no-service-$side/run-$run_n" "$work/wal-no-service-$side-$run_n.json" "$repo"
    tools changes "$work/wal/no-service-$side/run-$run_n" 70 "$tip_a"
  done
done
no_service_cut=(--cut N packages/daemon/internal/workflow "pi-legion / pi-legion"
                --before "$work/wal/no-service-w0" --after "$work/wal/no-service-w1" --wal-trial N)
REPORT_RUN=9000000012 report_of "$work/wal/w0/run-1" "$work/users-store.txt" "$work/m5ap-no-service.md" "${no_service_cut[@]}"
check_of "$work/m5ap-no-service.md" "$work/users-store.txt" "$work/wal/w0/run-1" "${no_service_cut[@]}"
check "check accepts a WAL trial with database windows but no workflow-owned Postgres service or service log" "$(is "$code" 0)"
check "each run names the workflow's own-service inapplicability outside its blank service WAL value" \
  "$(is "$(tools col "$work/m5ap-no-service.md" "WAL trial job totals" server | sort -u)/$(tools col "$work/m5ap-no-service.md" "WAL trial job totals" "WAL bytes" | tr '\n' '|')" \
    "not applicable: .github/workflows/ci-job-pi-legion.yaml job pi-legion has no Postgres service/||||")"
check "the cut keeps its database-using package and all its binary elapsed seconds on both sides" \
  "$(is "$(tools cell "$work/m5ap-no-service.md" Cuts package N)/$(tools cell "$work/m5ap-no-service.md" Cuts "before s" N)/$(tools cell "$work/m5ap-no-service.md" Cuts "after s" N)" \
    "packages/daemon/internal/workflow/840.45/840.45")"
for side in before after; do
  wal_bytes=8388608
  if [ "$side" = after ]; then wal_bytes=1048576; fi
  values=$(tools col "$work/m5ap-no-service.md" "WAL trial binary windows" "server WAL bytes" side "$side")
  check "the $side side still lists fourteen measured database WAL windows per attempt" \
    "$(is "$(wc -l <<<"$values")/$(grep -cv "^$wal_bytes\$" <<<"$values" || true)" "28/0")"
done
cp -R "$work/wal/no-service-w1" "$work/wal/no-service-w1-gap"
jq 'del(.jobs[0].binaries[13].readings[1][4].wal_insert_lsn)' \
  "$work/wal-no-service-w1-2.json" >"$work/wal-no-service-w1-gap-2.json"
tools synth "$work/wal/no-service-w1-gap/run-2" "$work/wal-no-service-w1-gap-2.json" "$repo"
tools changes "$work/wal/no-service-w1-gap/run-2" 70 "$tip_a"
no_service_gap_cut=(--cut N packages/daemon/internal/workflow "pi-legion / pi-legion"
                    --before "$work/wal/no-service-w0" --after "$work/wal/no-service-w1-gap" --wal-trial N)
REPORT_RUN=9000000012 report_of "$work/wal/w0/run-1" "$work/users-store.txt" "$work/m5ap-no-service-gap.md" "${no_service_gap_cut[@]}"
check_of "$work/m5ap-no-service-gap.md" "$work/users-store.txt" "$work/wal/w0/run-1" "${no_service_gap_cut[@]}"
fails_naming "without the last binary's WAL reading, check rejects that window alone despite the own-service N/A" \
  "^check: cut N: its after side's run 9000000012 attempt 2 lacks the server log of binary [0-9]+-[0-9]+ on service DISPATCH_TEST_DATABASE_URL cccccccccccc: not read: no WAL position in its readings\$" \
  "^check: 1 failures\$"

echo "M5ap: an unresolved workflow or job does not establish own-service inapplicability"
for unresolved in workflow job; do
  if [ "$unresolved" = workflow ]; then
    unresolved_job="unresolved-caller / pi-legion"
  else
    unresolved_job="pi-legion / unresolved-job"
  fi
  for side in w0 w1; do
    for run_n in 1 2; do
      jq --arg job "$unresolved_job" '.jobs[0] |= (.name = $job | .binaries = .binaries[:1])' \
        "$work/wal-no-service-$side-$run_n.json" >"$work/wal-unresolved-$unresolved-$side-$run_n.json"
      tools synth "$work/wal/unresolved-$unresolved-$side/run-$run_n" "$work/wal-unresolved-$unresolved-$side-$run_n.json" "$repo"
      tools changes "$work/wal/unresolved-$unresolved-$side/run-$run_n" 70 "$tip_a"
    done
  done
  unresolved_cut=(--cut U packages/daemon/internal/workflow "$unresolved_job"
                  --before "$work/wal/unresolved-$unresolved-w0" --after "$work/wal/unresolved-$unresolved-w1" --wal-trial U)
  REPORT_RUN=9000000012 report_of "$work/wal/w0/run-1" "$work/users-store.txt" "$work/m5ap-unresolved-$unresolved.md" "${unresolved_cut[@]}"
  check_of "$work/m5ap-unresolved-$unresolved.md" "$work/users-store.txt" "$work/wal/w0/run-1" "${unresolved_cut[@]}"
  # Each of the four runs also lacks its measured job's cache restores and workload, which an
  # unresolved workflow job cannot give: four own-service gaps, four restore gaps, four workload gaps.
  fails_naming "with an unresolved $unresolved, check still rejects each missing own-service log, and names each run's unread cache restores" \
    "cut U: its before side's run 9000000012 attempt 1 lacks the own service log of $unresolved_job" \
    "cut U: its before side's run 9000000012 attempt 1: job $unresolved_job: .*not read"
  check "... the four runs' own-service logs, as before, and their cache restores and workloads, which the unresolved job cannot show, and nothing else" \
    "$(is "$(grep -c 'lacks the own service log of' <<<"$out")|$(grep -c ': its workload: not read' <<<"$out")|$(only_failures 'lacks the own service log of' ': its cache restores: not read' ': its workload: not read')" "4|4|true")"
done

echo "M5l: kept holds a package's tests and their results at two runs, and names the main tip both merged"
# kept_run <name>: a copy of the coherent run as a pull-request run on main tip 600918f7: its
# changes job and that job's log, in place of the pod's stdout as the skip counter's log, which
# shows no checkout; prints its path.
kept_run() {
  local into
  into=$(variant "$1")
  rm "$into/job-$skips.log"
  tools changes "$into" "$changes" "$tip_a"
  echo "$into"
}
kept_before=$(kept_run m5l-before)
reader kept --before "$kept_before" --after "$kept_before" --package packages/daemon/internal/workflow --job pi-legion --repo "$repo"
check "the same run twice keeps every test" "$(is "$code" 0)"
check "... and kept names the main tip both sides merged their heads into" \
  "$(contains "$out" "^kept: every run of both sides merged its head into main tip $tip_a_sha\$")"
into=$(kept_run m5l-lost)
for file in "$into/go-test-events-$pi"/pi-legion-*-workflow-TestRigWorld-*.jsonl; do tools drop-test "$file" TestRigWorld/the_task; done
reader kept --before "$kept_before" --after "$into" --package packages/daemon/internal/workflow --job pi-legion --repo "$repo"
fails_naming "a lost subtest exits 1" '^kept: ran before and not after: TestRigWorld/the_task$'
into=$(kept_run m5l-skip)
for file in "$into/go-test-events-$pi"/pi-legion-*-workflow-TestRigWorld-*.jsonl; do tools set-result "$file" TestRigWorld skip; done
reader kept --before "$kept_before" --after "$into" --package packages/daemon/internal/workflow --job pi-legion --repo "$repo"
fails_naming "a new skip exits 1" '^kept: a new skip: TestRigWorld$'
into=$(kept_run m5l-later)
cp "$tip_b" "$into/job-$changes.log"
reader kept --before "$kept_before" --after "$into" --package packages/daemon/internal/workflow --job pi-legion --repo "$repo"
refuses_naming "an after run merged on another main tip exits 2, naming each run and its tip" \
  "^database_cost.py kept: packages/daemon/internal/workflow in pi-legion: the runs name more than one main tip: $kept_before $tip_a_sha, $into $tip_b_sha\$"
reader kept --before "$work/coherent" --after "$work/coherent" --package packages/daemon/internal/workflow --job pi-legion --repo "$coherent_tree"
refuses_naming "the merge group's coherent run, whose logs show no merge commit (its cache restores' and its skip counter's), exits 2 naming the run" \
  "^database_cost.py kept: packages/daemon/internal/workflow in pi-legion: $work/coherent holds no job log" 'Merge <head> into <base>'

echo "M5l: generated IDs vary only with same-head repeat evidence; occurrences and each attempt's outcomes stay separate"
# generated_kept <name> [variant]: build the small two-attempt fixtures and run the real kept command.
generated_kept() {
  tools kept-cases "$work/$1" "$repo" "$tip_a" "${2:-}"
  reader kept --before "$work/$1/before" --after "$work/$1/after" \
    --package packages/envoy/internal/dispatch/api --job "envoy-go-race-api / envoy-go-race-api (leg 1)" --repo "$repo"
}
generated_kept m5l-generated
check "UUID URL cases, loopback ports and 64-hex request IDs varying in repeated same-head attempts retain coverage" "$(is "$code" 0)"
generated_kept m5l-extra extra-pass
check "new passing tests remain allowed beside generated cases" "$(is "$code" 0)"
generated_kept m5l-generated-lost lost-generated
fails_naming "losing one of two generated URL occurrences in only the after re-run fails" \
  'ran before and not after: TestURLs/.*<uuid> \(2 occurrences before, 1 after\)' \
  "comparing before .* with after $work/m5l-generated-lost/after/run-2"
generated_kept m5l-static-uuid lost-static-uuid
fails_naming "replacing a stable UUID case by a third varying UUID does not hide the lost static case" \
  'ran before and not after: TestURLs/.*00000000-0000-4000-8000-000000000001'
generated_kept m5l-static-hash replace-static-hash
fails_naming "replacing the stable 64-hex case on both after attempts fails despite its generated-looking name" \
  "ran before and not after: TestCredential/request_$(printf 'a%.0s' {1..64})"
reader kept --before "$work/m5l-generated/before/run-1" --after "$work/m5l-generated/after/run-1" \
  --package packages/envoy/internal/dispatch/api --job "envoy-go-race-api / envoy-go-race-api (leg 1)" --repo "$repo"
fails_naming "one before/after pair alone cannot establish that different UUID or hash names are generated" \
  'ran before and not after: TestURLs/' 'ran before and not after: TestCredential/request_'
generated_kept m5l-raw-repeat lost-raw-repeat
fails_naming "losing a repeated raw name also preserves occurrence multiplicity" \
  'ran before and not after: TestRepeated/required \(2 occurrences before, 1 after\)'
generated_kept m5l-one-lost lost-one
fails_naming "a static case absent only in the after re-run is not unioned with the passing attempt" \
  '^kept: ran before and not after: TestKept/required$' \
  "comparing before .* with after $work/m5l-one-lost/after/run-2"
generated_kept m5l-one-skip skip-one
fails_naming "a skip only in the after re-run is not hidden by the passing attempt" \
  '^kept: a new skip: TestKept/required$' \
  "comparing before .* with after $work/m5l-one-skip/after/run-2"
generated_kept m5l-one-fail fail-one
fails_naming "a failure only in the after re-run is not hidden by the passing attempt" \
  '^kept: its result changed: TestKept/required: pass before, fail after$'
generated_kept m5l-swapped swapped-outcomes
fails_naming "the same union of pass and fail on both sides does not hide individual attempt changes" \
  '^kept: its result changed: TestKept/required: pass before, fail after$' \
  '^kept: its result changed: TestKept/required: fail before, pass after$'
generated_kept m5l-mixed-heads mixed-heads
fails_naming "two after attempts at different heads cannot establish generated-name variation" \
  'ran before and not after: TestURLs/'
generated_kept m5l-same-attempt same-attempt
fails_naming "duplicate attempt identities cannot establish generated-name variation" \
  'ran before and not after: TestURLs/'
refused="TestAnIssuesHandoffBodiesRead/an_id_that_is_not_a_UUID_is_refused"
generated_kept m5l-handoff
check "truncated and extra-length UUIDs varying in repeated same-head attempts retain coverage" "$(is "$code" 0)"
generated_kept m5l-prefix-lost lost-prefix
fails_naming "losing one of two generated truncated UUIDs in only the after re-run fails" \
  "^kept: ran before and not after: $refused/<uuid_prefix> \(2 occurrences before, 1 after\)\$" \
  "comparing before .* with after $work/m5l-prefix-lost/after/run-2"
generated_kept m5l-long-lost lost-long
fails_naming "losing one of two generated extra-length UUIDs in only the after re-run fails" \
  "^kept: ran before and not after: $refused/<uuid_long> \(2 occurrences before, 1 after\)\$" \
  "comparing before .* with after $work/m5l-long-lost/after/run-2"
generated_kept m5l-prefix-static lost-static-prefix
fails_naming "a stable 8-hex case replaced by a third varying truncated UUID stays literal and is lost" \
  "^kept: ran before and not after: $refused/cafef00d\$"
generated_kept m5l-long-static lost-static-long
fails_naming "a stable extra-length UUID case replaced by a third varying one stays literal and is lost" \
  "^kept: ran before and not after: $refused/00000000-0000-4000-8000-0000000000010\$"
generated_kept m5l-prefix-fail fail-prefix
fails_naming "a failure of one generated truncated UUID only in the after re-run is not hidden" \
  "^kept: its result changed: $refused/<uuid_prefix>: pass x2 before, fail, pass after\$" \
  "comparing before .* with after $work/m5l-prefix-fail/after/run-2"
generated_kept m5l-long-skip skip-long
fails_naming "a skip of one generated extra-length UUID only in the after re-run is not hidden" \
  "^kept: a new skip: $refused/<uuid_long>\$" \
  "comparing before .* with after $work/m5l-long-skip/after/run-2"
reader kept --before "$work/m5l-handoff/before/run-1" --after "$work/m5l-handoff/after/run-1" \
  --package packages/envoy/internal/dispatch/api --job "envoy-go-race-api / envoy-go-race-api (leg 1)" --repo "$repo"
fails_naming "one before/after pair alone cannot establish that different truncated or extra-length UUIDs are generated" \
  "^kept: ran before and not after: $refused/abc00406\$" \
  "^kept: ran before and not after: $refused/abc00406-0000-4000-8000-0000000004060\$"

echo "M5at: kept refuses an attempt whose measured job failed or was cancelled, by the job's name or its suite, before it reads a test of it"
api_leg1="envoy-go-race-api / envoy-go-race-api (leg 1)"
while read -r side attempt result run_id job; do
  into="$work/m5at-kept-$side-$attempt"
  rm -rf "$into"
  cp -R "$work/m5l-generated" "$into"
  tools job-result "$into/$side/run-$attempt" "$api_leg1" "{\"status\":\"completed\",\"conclusion\":\"$result\"}"
  reader kept --before "$into/before" --after "$into/after" --package packages/envoy/internal/dispatch/api --job "$job" --repo "$repo"
  refuses_naming "kept --job $job refuses the $side side's attempt $attempt, whose job's conclusion is $result, naming the attempt, the job, its status and its conclusion" \
    "^database_cost.py kept: $into/$side/run-$attempt: run $run_id attempt $attempt: job envoy-go-race-api / envoy-go-race-api \(leg 1\) \(id 91\) has status 'completed' and conclusion '$result'\. A measured job must have status 'completed' and conclusion 'success'\.\$"
done <<EOF
after 2 failure 9000000101 $api_leg1
before 1 cancelled 9000000100 envoy-go-race-api
EOF

echo "retained statement, server, phase and counter-window controls"
run_control_group retained-controls "$work/retained"
run_control_group diagnostic-cut-controls "$work/diagnostic"
run_control_group phase-peer-controls "$work/phase-peers"
run_control_group reader-correction-controls "$work/reader-corrections"
run_control_group population-peer-controls "$work/population-peers"
run_control_group enumeration-controls "$work/enumeration"

echo "C5d: list_corpus_census.py's harness"
set +e
census_out=$(bash "$script_dir/list_corpus_census.test.sh" 2>&1)
census_code=$?
set -e
check "list_corpus_census.test.sh passes" "$(is "$census_code" 0)"
[ "$census_code" = 0 ] || tail -n 20 <<<"$census_out" | sed 's/^/    /'

summary "database_cost.py: the reader of database-cost.md"

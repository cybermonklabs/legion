#!/usr/bin/env python3
"""The numbers a change to CI is measured by, read from one or two ci.yaml runs of
cybermonklabs/legion and from one commit, printed as one markdown report.

    ci_run_reading.py <run id> [<run id>] [--cache-dir <dir>] [--floor <calls>]
                      [--commit <sha> (--external-log <file> | --external-runner <command>)]
    ci_run_reading.py --commit <sha> (--external-log <file> | --external-runner <command>)
    ci_run_reading.py --external-query        (in a checkout of the commit, on the build cluster)

One tool with ci-reading.py, the window reading of the CI and merge path: this script loads the
repository's copy of that reader's version 23 (tools/bazelci/cmd/ci-test-results/pinned/
ci-reading-v23.py), refuses it unless its sha256 is the one ci-test-results pins it at (R1_SHA256),
and reads GitHub through that copy's own GitHub class, jobs_of, job_minutes, read_prs and job_log.
So a run's jobs, its runner-minutes, its queue events and its logs are read as the window reading
reads them, with its cache layout: --cache-dir keeps each REST answer as <sha1(path)>.json, each
GraphQL answer as <sha1(query)>.json and each job log as logs/<job id>.log.gz, and a second reading
reads the cache and makes no call. The default cache is $XDG_CACHE_HOME/legion-ci-run-reading
(~/.cache when XDG_CACHE_HOME is unset). It stops, exit 3, when the core budget an answer's
X-RateLimit-Remaining reports falls below --floor (default 5,000, the calls kept for every other
reader of the same budget); it never asks `gh api rate_limit`, which can read another counter than
the one its calls spend.

Each run, in the order given:
- The run (`actions/runs/<id>`), read anew unless the cache holds it completed. A run not completed
  is read no further and its numbers are UNKNOWN: its jobs and logs still change, and the cache keeps
  every answer.
- Its head and that commit's tree (`git/commits/<sha>`).
- Queue entry: for a `merge_group` run, the last AddedToMergeQueueEvent at or before the run's
  creation of the pull request its branch names (gh-readonly-queue/main/pr-<n>-<sha>). Any other run
  has no entry in GitHub's merge queue, so its time starts at its creation.
- `ci-ok`: the verdict job, `ci-ok` or `ci-ok (<suffix>)` (ci.yaml names it `ci-ok (dispatch)` in a
  dispatch on a branch other than main). Its latest successful completion, as the window reading
  takes `ci-ok`'s; with none, its first failed completion, named as such.
- Jobs started: the jobs that got a runner. Runner-minutes: each job's seconds rounded up to a whole
  minute, re-run copies dropped (job_minutes and jobs_of).
- Bazel test targets: from the log of every job that got a runner, each line of Bazel's test
  summary (`<label>  [(cached) ]<STATUS>[ in <seconds>s]`), in every `bazel test` the job ran: a
  leg's ordinary run, the image tests its prepare step runs, and a scheduled run's fresh run.
  Executed: a result not `(cached)` that has a time. Its test seconds are Bazel's `in Ns`, or for a
  test Bazel ran more than once (shards, attempts) the `Stats over N runs` line's avg times N, the
  sum of its runs. A target is counted once a run, and its test-minutes sum every execution of it in
  the run. Cached: a target whose every result in the run is `(cached)`. No result: a target with
  neither (NO STATUS, FAILED TO BUILD). Longest executed test: the largest `in Ns`, which for a test
  run more than once is its longest run.
  These are UNKNOWN for a run when the log of a job that got a runner cannot be read (GitHub has
  none, or refuses it), when a summary has no `Executed N out of M tests` line after it (a cut log),
  when a leg's `ci-leg: ... runs N target(s)` has no `the ordinary run exited` after it, or when a
  summary's lines disagree with Bazel's own `Executed N out of M tests` (N executed, M in all).
  UNKNOWN is never printed as 0.
- Control: each leg's own `actual executed test work N s` line (ci-leg.sh's reading of its BEP),
  against this reading of the same ordinary run, the summary before its `the ordinary run exited`.

Two runs: their trees, and the targets both executed with the test-minutes of each run. Only runs
of one tree make those reruns of an unchanged tree; for two trees the report refuses that name and
prints the overlap as what it is.

A commit: the repository's tests that carry `external`, `requires-network` or `no-sandbox`, counted
over `bazel query --output=xml --noxml:default_values 'tests(//...)'`, the reading targets.py makes
of a test's tags, so a tag a macro adds counts. That query loads the whole repository, so it runs on
the build cluster, never here: --external-query is the program a Job there runs in a checkout of the
commit (BAZEL names the Bazel command, default bazel), and it prints one block, the commit, its
tree, Bazel's version and every test with its tags, between `ci-run-reading external-query begin`
and `ci-run-reading external-query end <tests>`. --external-log reads that block from a saved Job
log; --external-runner runs `<command> <commit>`, a program that runs --external-query in such a
Job and prints its log, and reads the block from its output. A block that is cut, whose count
disagrees with its lines, or whose commit is not the one asked for, is refused and the count is
UNKNOWN.

Exit status: 0 when every number printed; 1 when an item is UNKNOWN (each is named in the report);
2 for a wrong usage or a pinned copy that is not the pinned one; 3 when the budget stopped the
reading. Standard library only. Its tests are in ci_run_reading_test.py.
"""
import argparse
import collections
import hashlib
import importlib.util
import json
import os
import re
import subprocess
import sys
import tempfile
import xml.etree.ElementTree as ET
from datetime import datetime, timezone

HERE = os.path.dirname(os.path.abspath(__file__))
R1_COPY = os.path.normpath(os.path.join(HERE, "..", "..", "tools", "bazelci", "cmd", "ci-test-results", "pinned",
                                        "ci-reading-v23.py"))
R1_SHA256 = "296131373b7e83ca2ef18e95bf4635049b99bc2ad26b09f253f778e42ea4c2d6"   # ci-test-results' readingPins
GQL_FLOOR = 1000
EXTERNAL_TAGS = ("external", "requires-network", "no-sandbox")
INNER_TAGS = ("ci-inner", "ci-service-inner")
BLOCK_BEGIN = "ci-run-reading external-query begin"
BLOCK_END = "ci-run-reading external-query end"
BLOCK_FAILED = "ci-run-reading external-query failed"

# Bazel's test summary: `//pkg:t      (cached) PASSED in 0.6s`, `FLAKY, failed in 1 out of 2 in 4.5s`, and for a
# test run more than once the line under it, `  Stats over 4 runs: max = 146.3s, min = 101.8s, avg = 126.6s, ...`.
SUMMARY = re.compile(r"^(?P<label>(?:@@?[^/\s]*)?//\S+)\s+(?P<cached>\(cached\) )?"
                     r"(?P<status>PASSED|FAILED TO BUILD|FAILED|FLAKY|TIMEOUT|NO STATUS|INCOMPLETE|SKIPPED|"
                     r"REMOTE FAILURE|BUILD FAILED)\b(?P<rest>.*)$")
TIME = re.compile(r" in (\d+(?:\.\d+)?)s\s*$")
STATS = re.compile(r"^\s+Stats over (\d+) runs: max = [\d.]+s, min = [\d.]+s, avg = (\d+(?:\.\d+)?)s")
EXECUTED = re.compile(r"^Executed (\d+) out of (\d+) tests?:")
# ci-leg.sh's lines: a leg's part, the end of its ordinary run, and its reading of that run's BEP.
LEG_RUNS = re.compile(r"^ci-leg: (\S+) leg (\S+) runs (\d+) target\(s\):")
LEG_END = re.compile(r"^ci-leg: (\S+) leg (\S+): the ordinary run exited")
LEG_WORK = re.compile(r"^ci-leg: (\S+) leg (\S+): predicted test work .*?; actual executed test work "
                      r"(?P<work>\d+(?:\.\d+)?|unknown)(?P<partial> \(partial BEP\))? s;")
ANSI = re.compile(r"\x1b\[[0-9;]*m")
STAMP = re.compile(r"^\d{4}-\d\d-\d\dT[\d:.]+Z ?")
TEST_LINE = re.compile(r"^test (\S+) (\[.*\])$")


class Refused(Exception):
    pass


def load_r1():
    """The pinned copy of ci-reading.py version 23, run from the bytes its sha256 was checked on."""
    with open(R1_COPY, "rb") as fh:
        data = fh.read()
    digest = hashlib.sha256(data).hexdigest()
    if digest != R1_SHA256:
        raise Refused(f"{R1_COPY} has sha256 {digest}, not {R1_SHA256}, the one ci-test-results pins it at")
    spec = importlib.util.spec_from_loader("ci_reading_v23", loader=None, origin=R1_COPY)
    module = importlib.util.module_from_spec(spec)
    module.__file__ = R1_COPY
    exec(compile(data, R1_COPY, "exec"), module.__dict__)   # its main runs only as __main__
    return module


def github(r1, cache_dir, floor):
    class GitHub(r1.GitHub):
        def rate_limit(self):
            """The core budget the last answer's X-RateLimit-Remaining gave: `gh api rate_limit` can read another
            counter than the one the calls spend, so it is never asked."""
            return self.remaining
    return GitHub(cache_dir, floor, GQL_FLOOR)


def iso(t):
    return datetime.fromtimestamp(t, timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def minutes(seconds):
    return f"{seconds / 60:,.1f}"


def is_verdict(name):
    return name == "ci-ok" or name.startswith("ci-ok (")


# ---------------------------------------------------------------------------------------------- a job's log
def parse_log(raw):
    """What one job's log says of the Bazel tests it ran: each summary's results and Bazel's own count of them, and
    each leg's ordinary run beside the leg's own reading of its BEP."""
    results, summaries, legs, problems = [], [], [], []
    summary, last, after_result = [], None, False
    started, open_leg = {}, None
    for line in raw:
        text = STAMP.sub("", ANSI.sub("", line.rstrip("\r\n")))
        m = SUMMARY.match(text)
        if m:
            t = TIME.search(m["rest"])
            seconds = float(t[1]) if t else None
            summary.append({"label": m["label"], "cached": bool(m["cached"]), "status": m["status"],
                            "seconds": seconds, "longest": seconds, "runs": 1})
            after_result = True
            continue
        s = STATS.match(text) if after_result else None
        after_result = False
        if s:
            summary[-1]["runs"] = int(s[1])
            if summary[-1]["seconds"] is not None:
                summary[-1]["seconds"] = int(s[1]) * float(s[2])
            continue
        e = EXECUTED.match(text)
        if e:
            executed = sum(1 for r in summary if not r["cached"] and r["seconds"] is not None)
            if (executed, len(summary)) != (int(e[1]), int(e[2])):
                problems.append(f"a summary of {len(summary)} results, {executed} executed, where Bazel's own line "
                                f"says `Executed {e[1]} out of {e[2]}`")
            summaries.append(summary)
            results += summary
            last, summary = summary, []
            continue
        g = LEG_RUNS.match(text)
        if g:
            if int(g[3]) > 0:
                started[f"{g[1]} leg {g[2]}"] = True
            last = None
            continue
        g = LEG_END.match(text)
        if g:
            leg = f"{g[1]} leg {g[2]}"
            started[leg] = False
            ran = [r for r in last or [] if not r["cached"] and r["seconds"] is not None]
            open_leg = {"leg": leg, "runs": sum(r["runs"] for r in ran), "reported": None,
                        "parsed": sum(r["seconds"] for r in ran) if last is not None else None}
            legs.append(open_leg)
            continue
        g = LEG_WORK.match(text)
        if g and open_leg is not None and open_leg["leg"] == f"{g[1]} leg {g[2]}":
            open_leg["reported"] = None if g["work"] == "unknown" or g["partial"] else float(g["work"])
            open_leg = None
    if summary:
        problems.append(f"{len(summary)} test summary lines with no `Executed N out of M tests` line after them "
                        "(the log is cut)")
    problems += [f"`{leg}` ran its part, and its ordinary run has no end in the log" for leg, open_ in started.items()
                 if open_]
    return {"results": results, "summaries": len(summaries), "legs": legs, "problems": problems}


# ---------------------------------------------------------------------------------------------- one run
def read_run(r1, gh, run_id):
    """The run, read anew unless the cache holds it completed (an unfinished run's answer would be kept stale)."""
    path = f"{r1.R}/runs/{run_id}"
    f = gh._file(path)
    d = gh._load(f)
    if d is not None and d.get("status") != "completed":
        os.remove(f)
    return r1.slim_run(gh.rest(path))


def tree_of(r1, gh, sha):
    return gh.rest(f"repos/{r1.REPO}/git/commits/{sha}")["tree"]["sha"]


def queue_entry(r1, gh, run, unknown):
    """(time, text) of the queue entry of a merge_group run, or (None, why there is none)."""
    if run.event != "merge_group":
        return None, f"none: a `{run.event}` run has no entry in GitHub's merge queue"
    n = r1.queue_pr(run)
    if n is None:
        unknown.append((f"run {run.id}", f"its branch {run.head_branch} names no pull request"))
        return None, f"UNKNOWN: the branch `{run.head_branch}` names no pull request"
    missing = []
    try:
        prs = r1.read_prs(gh, {n}, missing)
    except r1.ApiError as e:
        prs, missing = {}, [str(e)]
    if n not in prs:
        unknown.append((f"run {run.id}", f"pull request #{n}'s timeline could not be read ({missing})"))
        return None, f"UNKNOWN: #{n}'s timeline could not be read"
    entries = [e[0] for e in prs[n]["events"] if e[1] == "AddedToMergeQueueEvent" and e[0] <= run.created]
    if not entries:
        unknown.append((f"run {run.id}", f"#{n} has no AddedToMergeQueueEvent before the run's creation"))
        return None, f"UNKNOWN: #{n} has no enqueue before the run's creation"
    return max(entries), f"#{n} entered GitHub's merge queue at {iso(max(entries))}"


def read_logs(r1, gh, jobs, log_dir):
    """Each started job's parsed log, or why it could not be read."""
    def one(j):
        try:
            raw = gh.job_log(log_dir, j.id)
        except r1.ApiError as e:
            return j, None, f"its log was refused ({e})"
        if raw is None:
            return j, None, "GitHub holds no log of it (404 or 410)"
        return j, parse_log(raw), None
    return r1.pmap(one, jobs)


def reading_of_run(r1, gh, run_id, log_dir, unknown):
    """The report lines of one run, and what the pair needs of it: its tree and its executed targets (None when
    unknown)."""
    out = [f"## Run {run_id}", ""]
    try:
        run = read_run(r1, gh, run_id)
    except r1.ApiError as e:
        unknown.append((f"run {run_id}", f"it could not be read ({e})"))
        return out + [f"- UNKNOWN: the run could not be read ({e}).", ""], {"tree": None, "executed": None}
    out.append(f"- `{run.event}` run of `{run.path}` on `{run.head_branch}`, attempt {run.attempt}, "
               f"{run.status}{' ' + run.conclusion if run.conclusion else ''}, created {iso(run.created)}.")
    try:
        tree = tree_of(r1, gh, run.head_sha)
        out.append(f"- Head {run.head_sha}, tree {tree}.")
    except r1.ApiError as e:
        tree = None
        unknown.append((f"run {run_id}", f"the tree of its head {run.head_sha} could not be read ({e})"))
        out.append(f"- Head {run.head_sha}, tree UNKNOWN ({e}).")
    if run.status != "completed":
        unknown.append((f"run {run_id}", f"it is {run.status}, so its jobs and logs still change"))
        return out + [f"- UNKNOWN: the run is {run.status}; read it once it has completed.", ""], \
            {"tree": tree, "executed": None}

    entry, entry_text = queue_entry(r1, gh, run, unknown)
    try:
        jobs = r1.jobs_of(gh, run)
    except r1.ApiError as e:
        unknown.append((f"run {run_id}", f"its jobs could not be read ({e})"))
        return out + [f"- Queue entry: {entry_text}.", f"- UNKNOWN: its jobs could not be read ({e}).", ""], \
            {"tree": tree, "executed": None}
    verdicts = [j for j in jobs if is_verdict(j.name) and j.completed and j.conclusion in ("success", "failure")]
    ok = [j for j in verdicts if j.conclusion == "success"]
    out.append(f"- Queue entry: {entry_text}.")
    if ok:
        j = max(ok, key=lambda j: j.completed)
        t = j.completed
        out.append(f"- `{j.name}` succeeded at {iso(t)}: run created -> `ci-ok` **{minutes(t - run.created)} min**; "
                   "queue entry -> `ci-ok` " + (f"**{minutes(t - entry)} min**." if entry is not None else "n/a."))
    elif verdicts:
        j = min(verdicts, key=lambda j: j.completed)
        out.append(f"- `{j.name}` failed at {iso(j.completed)}, run created -> that failure "
                   f"{minutes(j.completed - run.created)} min; no `ci-ok` success.")
    else:
        unknown.append((f"run {run_id}", "no `ci-ok` job completed with success or failure"))
        out.append("- `ci-ok`: UNKNOWN, no `ci-ok` job completed with success or failure.")
    got = [j for j in jobs if r1.job_minutes(j) > 0 or (j.started and j.runner)]
    out.append(f"- Jobs: {len(jobs)} listed, **{len(got)} started** (got a runner), "
               f"**{sum(r1.job_minutes(j) for j in jobs):,} runner-minutes**.")

    logs = read_logs(r1, gh, got, log_dir)
    problems = [f"`{j.name}` ({j.id}): {why}" for j, _, why in logs if why] + \
               [f"`{j.name}` ({j.id}): {p}" for j, parsed, _ in logs if parsed for p in parsed["problems"]]
    read = sum(1 for _, parsed, _ in logs if parsed)
    if problems:
        for p in problems:
            unknown.append((f"run {run_id}", p))
        out += [f"- Bazel test targets: UNKNOWN, from the logs of the {len(got)} started jobs ({read} read):"]
        out += [f"  - {p}" for p in problems]
        return out + [""], {"tree": tree, "executed": None}

    executed = collections.defaultdict(lambda: {"seconds": 0.0, "in": 0.0, "longest": -1.0, "executions": 0})
    cached, no_result = set(), set()
    summaries = 0
    for j, parsed, _ in logs:
        summaries += parsed["summaries"]
        for r in parsed["results"]:
            if r["cached"]:
                cached.add(r["label"])
            elif r["seconds"] is None:
                no_result.add(r["label"])
            else:
                x = executed[r["label"]]
                x["seconds"] += r["seconds"]
                x["in"] += r["longest"]
                x["executions"] += 1
                if r["longest"] > x["longest"]:
                    x["longest"], x["longest_job"] = r["longest"], j.name
    cached -= set(executed)
    no_result -= set(executed) | cached
    total = sum(x["seconds"] for x in executed.values())
    runs_n = sum(x["executions"] for x in executed.values())
    out.append(f"- Bazel test targets, from the logs of the {len(got)} started jobs ({read} read, {summaries} test "
               f"summaries): **executed {len(executed)}**" + (f" ({runs_n} executions)" if runs_n != len(executed) else "")
               + f", **{minutes(total)} test-minutes**; **cached {len(cached)}**; no result {len(no_result)}.")
    if executed:
        label, x = max(executed.items(), key=lambda kv: (kv[1]["longest"], kv[0]))
        out.append(f"- Longest executed test: `{label}`, {minutes(x['longest'])} min, in `{x['longest_job']}`.")
    legs = [leg for _, parsed, _ in logs for leg in parsed["legs"]]
    paired = [leg for leg in legs if leg["parsed"] is not None and leg["reported"] is not None]
    agree = [leg for leg in paired if abs(leg["parsed"] - leg["reported"]) <= 0.05 * leg["runs"] + 0.01]
    if legs:
        out.append(f"- Control: the {len(paired)} legs whose log gives their ordinary run's `actual executed test work` "
                   f"sum to {minutes(sum(leg['reported'] for leg in paired))} min, and this reading of the same "
                   f"ordinary runs to {minutes(sum(leg['parsed'] for leg in paired))} min; {len(agree)} of {len(paired)} "
                   "legs agree within the summary's rounding (0.05 s a run)."
                   + (f" Legs with no figure on one side: " + ", ".join(f"`{leg['leg']}`" for leg in legs
                                                                         if leg not in paired) + "."
                      if len(legs) > len(paired) else ""))
    else:
        out.append("- Control: no job of this run is a leg that prints its own `actual executed test work`.")
    for leg in paired:
        if leg not in agree:
            out.append(f"  - `{leg['leg']}` disagrees: its own line {leg['reported']:.1f} s, this reading "
                       f"{leg['parsed']:.1f} s.")
    return out + [""], {"tree": tree, "executed": dict(executed)}


def pair_section(a, b, ra, rb, unknown):
    out = [f"## Runs {a} and {b}", ""]
    if ra["tree"] is None or rb["tree"] is None:
        unknown.append((f"runs {a} and {b}", "a tree could not be read"))
        return out + ["- UNKNOWN: a run's tree could not be read, so whether they tested one tree is unknown.", ""]
    same = ra["tree"] == rb["tree"]
    out.append(f"- Trees: {'one tree, ' + ra['tree'] if same else 'two trees, ' + ra['tree'] + ' and ' + rb['tree']}.")
    if ra["executed"] is None or rb["executed"] is None:
        unknown.append((f"runs {a} and {b}", "a run's executed targets are unknown"))
        return out + ["- Targets executed in both: UNKNOWN, a run's executed targets are unknown (above).", ""]
    ea, eb = ra["executed"], rb["executed"]
    both = sorted(set(ea) & set(eb), key=lambda k: (-eb[k]["seconds"], k))
    in_b = sum(eb[k]["seconds"] for k in both)
    in_a = sum(ea[k]["seconds"] for k in both)
    numbers = (f"{len(both)} of the {len(ea)} targets run {a} executed, **{minutes(in_b)} test-minutes** in run {b} "
               f"({minutes(in_a)} in run {a})")
    if same:
        out.append(f"- Reruns of an unchanged tree: **{len(both)} targets**. Run {b} executed again {numbers}. Bazel's "
                   f"`in Ns` alone, which for a test run more than once is its longest run, sums to "
                   f"{minutes(sum(eb[k]['in'] for k in both))} of those minutes in run {b}.")
    else:
        out.append(f"- Reruns of an unchanged tree: refused, the runs tested two trees, so a target both executed is no "
                   f"rerun of one tree. Executed by both runs, each on its own tree: {numbers}.")
    out.append("")
    out.append(f"Targets executed in both, by test-minutes in run {b}:")
    out.append("")
    out += [f"- `{k}`: {minutes(eb[k]['seconds'])} min in run {b}, {minutes(ea[k]['seconds'])} in run {a}" for k in both]
    return out + [""]


# ---------------------------------------------------------------------------------------------- external tests
def external_query():
    """In a checkout of the commit: every test of `tests(//...)` with its tags, printed as one block."""
    bazel = os.environ.get("BAZEL", "bazel")

    def git(*args):
        return subprocess.run(["git", *args], capture_output=True, text=True, check=True).stdout.strip()
    try:
        commit, tree = git("rev-parse", "HEAD"), git("rev-parse", "HEAD^{tree}")
        version = subprocess.run([bazel, "--version"], capture_output=True, text=True)
        with tempfile.TemporaryFile() as xml:
            query = subprocess.run([bazel, "query", "--output=xml", "--noxml:default_values", "tests(//...)"],
                                   stdout=xml, stderr=subprocess.PIPE)
            if query.returncode != 0:
                print("\n".join(query.stderr.decode(errors="replace").splitlines()[-40:]))
                print(f"{BLOCK_FAILED}: bazel query exited {query.returncode} at {commit}")
                return 1
            xml.seek(0)
            root = ET.parse(xml).getroot()
    except subprocess.CalledProcessError as e:
        print(f"{BLOCK_FAILED}: {' '.join(e.cmd)} exited {e.returncode}: {e.stderr.strip()}")
        return 1
    except (OSError, ET.ParseError) as e:
        print(f"{BLOCK_FAILED}: {e}")
        return 1
    tests = {}
    for rule in root.iter("rule"):
        tags = [s.get("value") for lst in rule.findall("list") if lst.get("name") == "tags" for s in lst.findall("string")]
        tests[rule.get("name")] = sorted(tags)
    print(BLOCK_BEGIN)
    print(f"commit {commit}")
    print(f"tree {tree}")
    print(f"bazel {version.stdout.strip() or 'unknown'}")
    print(f"tests {len(tests)}")
    for label in sorted(tests):
        print(f"test {label} {json.dumps(tests[label], separators=(',', ':'))}")
    print(f"{BLOCK_END} {len(tests)}")
    return 0


def read_block(text):
    """The last whole block of --external-query in text: {commit, tree, bazel, tests: {label: tags}}."""
    lines = [line.strip() for line in text.splitlines()]
    failed = [line for line in lines if line.startswith(BLOCK_FAILED)]
    begins = [i for i, line in enumerate(lines) if line == BLOCK_BEGIN]
    if not begins:
        raise Refused(failed[-1] if failed else f"the output holds no `{BLOCK_BEGIN}` line")
    body = lines[begins[-1] + 1:]
    ends = [i for i, line in enumerate(body) if line.startswith(BLOCK_END + " ")]
    if not ends:
        raise Refused("the block has no end line: the output is cut")
    body, end = body[:ends[0]], body[ends[0]]
    head = dict(line.split(" ", 1) for line in body[:4] if " " in line)
    if [line.split(" ", 1)[0] for line in body[:4]] != ["commit", "tree", "bazel", "tests"]:
        raise Refused("the block does not begin with its commit, tree, bazel and tests lines")
    if not re.fullmatch(r"[0-9a-f]{40}", head["commit"]) or not re.fullmatch(r"[0-9a-f]{40}", head["tree"]):
        raise Refused(f"the block names no full commit and tree ({head['commit']}, {head['tree']})")
    tests = {}
    for line in body[4:]:
        m = TEST_LINE.match(line)
        if not m:
            raise Refused(f"a line of the block is no test line: {line[:120]}")
        tags = json.loads(m[2])
        if not isinstance(tags, list) or not all(isinstance(t, str) for t in tags):
            raise Refused(f"the tags of {m[1]} are no list of strings")
        tests[m[1]] = tags
    counts = {head["tests"], end[len(BLOCK_END) + 1:], str(len(tests))}
    if len(counts) != 1:
        raise Refused(f"the block's counts disagree: its tests line says {head['tests']}, its end line "
                      f"{end[len(BLOCK_END) + 1:]}, and it holds {len(tests)} test lines")
    return {"commit": head["commit"], "tree": head["tree"], "bazel": head["bazel"], "tests": tests}


def external_section(commit, text, source, unknown):
    out = [f"## External tests at {commit}", ""]
    try:
        block = read_block(text)
        if not block["commit"].startswith(commit.lower()):
            raise Refused(f"the block is of commit {block['commit']}, not {commit}")
    except (Refused, ValueError) as e:
        unknown.append((f"commit {commit}", f"its external tests: {e}"))
        return out + [f"- External tests: UNKNOWN, the query's output from {source} is refused: {e}.", ""]
    tests = block["tests"]
    ext = {label: tags for label, tags in tests.items() if any(t in EXTERNAL_TAGS for t in tags)}
    by_tag = {t: sum(1 for tags in ext.values() if t in tags) for t in EXTERNAL_TAGS}
    manual = sum(1 for tags in ext.values() if "manual" in tags)
    inner = sum(1 for tags in ext.values() if any(t in INNER_TAGS for t in tags))
    out += [f"`bazel query --output=xml --noxml:default_values 'tests(//...)'` at commit {block['commit']} (tree "
            f"{block['tree']}, {block['bazel']}), from {source}.", "",
            f"- Tests: {len(tests):,}. **External: {len(ext):,}**, the tests that carry `external`, `requires-network` "
            "or `no-sandbox`.",
            "- By tag (a test can carry several): " + ", ".join(f"`{t}` {n:,}" for t, n in by_tag.items()) + ". "
            f"Of the {len(ext):,}, tagged `manual`: {manual:,}; inner tests of a wrapper (`ci-inner`, "
            f"`ci-service-inner`): {inner:,}.", "",
            f"The {len(ext):,} external tests, with those of their tags:", ""]
    shown = EXTERNAL_TAGS + ("manual",) + INNER_TAGS
    out += [f"- `{label}`: " + ", ".join(t for t in shown if t in tags) for label, tags in sorted(ext.items())]
    return out + [""]


# ---------------------------------------------------------------------------------------------- the report
def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split("\n\n")[0].replace("\n", " "))
    ap.add_argument("runs", nargs="*", type=int, help="one or two ci.yaml run ids")
    ap.add_argument("--commit", help="the commit whose external tests to count (a full or abbreviated sha)")
    ap.add_argument("--external-log", help="a saved log of the build-cluster Job that ran --external-query")
    ap.add_argument("--external-runner", help="a command that runs --external-query at <commit> on the build cluster "
                                              "and prints its log; called as <command> <commit>")
    ap.add_argument("--external-query", action="store_true", help="print the query's block (in a checkout, in the Job)")
    cache = os.path.join(os.environ.get("XDG_CACHE_HOME") or os.path.join(os.path.expanduser("~"), ".cache"),
                         "legion-ci-run-reading")
    ap.add_argument("--cache-dir", default=cache, help=f"where GitHub's answers are kept (default {cache})")
    ap.add_argument("--floor", type=int, default=5000, help="stop when the core budget falls below this many calls")
    a = ap.parse_args(argv)
    if a.external_query:
        if a.runs or a.commit or a.external_log or a.external_runner:
            ap.error("--external-query takes no other argument")
        return external_query()
    if len(a.runs) > 2 or (len(a.runs) == 2 and a.runs[0] == a.runs[1]) or any(r <= 0 for r in a.runs):
        ap.error("give one run id, or two different ones")
    if not a.runs and not a.commit:
        ap.error("give a run id, or --commit")
    if a.commit and not re.fullmatch(r"[0-9a-fA-F]{7,40}", a.commit):
        ap.error(f"--commit {a.commit} is no sha")
    if a.commit and bool(a.external_log) == bool(a.external_runner):
        ap.error("--commit takes the query's output from exactly one of --external-log and --external-runner: the "
                 "query loads the whole repository, so it runs on the build cluster, never here")
    if (a.external_log or a.external_runner) and not a.commit:
        ap.error("--external-log and --external-runner take --commit")

    unknown, out = [], []
    gh = None
    if a.runs:
        try:
            r1 = load_r1()
        except (Refused, OSError) as e:
            print(f"ci_run_reading: {e}", file=sys.stderr)
            return 2
        gh = github(r1, a.cache_dir, a.floor)
        try:
            readings = []
            for run_id in a.runs:
                lines, reading = reading_of_run(r1, gh, run_id, os.path.join(a.cache_dir, "logs"), unknown)
                out += lines
                readings.append(reading)
            if len(a.runs) == 2:
                out += pair_section(a.runs[0], a.runs[1], readings[0], readings[1], unknown)
        except r1.Budget as e:
            print(f"ci_run_reading: stopped, {e}. {gh.rest_calls} REST calls made; run it again after the reset (the "
                  "cache keeps every answer read).", file=sys.stderr)
            return 3
    if a.commit:
        try:
            if a.external_log:
                with open(a.external_log, encoding="utf-8", errors="replace") as fh:
                    text, source = fh.read(), f"the log `{a.external_log}`"
            else:
                p = subprocess.run([a.external_runner, a.commit], stdout=subprocess.PIPE, text=True, errors="replace")
                text, source = p.stdout, f"the runner `{a.external_runner}` (exit {p.returncode})"
        except OSError as e:
            text, source = "", f"{a.external_log or a.external_runner}, which could not be read or run ({e})"
        out += external_section(a.commit, text, source, unknown)

    head = [f"# CI run reading of cybermonklabs/legion: " + ", ".join(
                [f"run {r}" for r in a.runs] + ([f"commit {a.commit}"] if a.commit else [])), "",
            f"- This read: {iso(datetime.now(timezone.utc).timestamp())}."]
    if gh is not None:
        head.append(f"- GitHub: REST {gh.rest_calls:,} calls made and {gh.rest_cached:,} answered from the cache in "
                    f"`{a.cache_dir}` (core budget left {gh.remaining if gh.remaining is not None else 'not read'}, "
                    f"floor {a.floor:,}); GraphQL {gh.gql_calls:,} queries made and {gh.gql_cached:,} answered from "
                    "the cache. GitHub is read through the pinned copy of ci-reading.py version 23 "
                    f"(sha256 {R1_SHA256[:12]}).")
    head.append(f"- UNKNOWN: {len(unknown)}" + (", each named below and listed at the end." if unknown else "."))
    print("\n".join(head + [""] + out).rstrip("\n"))
    if unknown:
        print("\n## UNKNOWN\n")
        print("\n".join(f"- UNKNOWN {k}: {why}" for k, why in unknown))
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())

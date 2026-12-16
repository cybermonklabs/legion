"""Tests of ci_run_reading.py: the script runs as a command against a stand-in gh, which serves runs, jobs, commits,
job logs and pull-request timelines from a fixture and records every call, and against a stand-in Bazel for the
external query. Nothing reaches the network.

Run from .github/scripts: python3 -B -m unittest -v ci_run_reading_test
"""
import json
import os
import shutil
import stat
import subprocess
import sys
import tempfile
import unittest

import ci_run_reading

HERE = os.path.dirname(os.path.abspath(__file__))
SCRIPT = os.path.join(HERE, "ci_run_reading.py")
RUNS = "repos/cybermonklabs/legion/actions/runs"
COMMITS = "repos/cybermonklabs/legion/git/commits"

FAKE_GH = r'''#!/usr/bin/env python3
import json, os, sys
fx = json.load(open(os.environ["FAKE_GH_FIXTURE"]))
args = sys.argv[1:]
with open(os.environ["FAKE_GH_CALLS"], "a") as fh:
    fh.write(json.dumps(args) + "\n")
if args == ["api", "--help"]:
    print("      --allow-escape-sequences   Allow ANSI escape sequences in the output")
    sys.exit(0)
if args[:2] == ["api", "graphql"]:
    query = next(a[len("query="):] for a in args if a.startswith("query="))
    for key, answer in fx.get("graphql", {}).items():
        if key in query:
            print(json.dumps(answer))
            sys.exit(0)
    print(json.dumps({"errors": [{"type": "INTERNAL", "message": "no fixture"}]}))
    sys.exit(1)
if args[:2] == ["api", "-i"] and len(args) == 3:
    path = args[2]
    status = fx.get("status", {}).get(path, 200 if path in fx["rest"] else 404)
    reason = "OK" if status == 200 else "Not Found"
    sys.stdout.write(f"HTTP/2.0 {status} {reason}\r\nX-Ratelimit-Remaining: {fx.get('remaining', 9000)}\r\n\r\n")
    sys.stdout.write(json.dumps(fx["rest"].get(path, {"message": "Not Found"})))
    sys.exit(0 if status == 200 else 1)
if args and args[0] == "api" and args[-1].endswith("/logs"):
    job = args[-1].split("/")[-2]
    if job in fx.get("log_errors", {}):
        sys.stderr.write(fx["log_errors"][job] + "\n")
        sys.exit(1)
    if job not in fx.get("logs", {}):
        sys.stderr.write(f"gh: no fixture log of job {job} (HTTP 500)\n")
        sys.exit(1)
    sys.stdout.write(fx["logs"][job])
    sys.exit(0)
sys.stderr.write(f"stand-in gh: no answer for {args}\n")
sys.exit(99)
'''

FAKE_BAZEL = r'''#!/usr/bin/env python3
import os, sys
if sys.argv[1:] == ["--version"]:
    print("bazel 9.9.9")
    sys.exit(0)
if sys.argv[1] == "query":
    if os.environ.get("FAKE_BAZEL_FAIL"):
        sys.stderr.write("ERROR: no such package 'x': BUILD file not found\n")
        sys.exit(7)
    sys.stdout.write(open(os.environ["FAKE_BAZEL_XML"]).read())
    sys.exit(0)
sys.exit(2)
'''

QUERY_XML = """<?xml version="1.1" encoding="UTF-8" standalone="no"?>
<query version="2">
    <rule class="sh_test" location="/w/a/BUILD.bazel:1:1" name="//a:net_test">
        <list name="tags">
            <string value="requires-network"/>
            <string value="external"/>
        </list>
    </rule>
    <rule class="go_test" location="/w/a/BUILD.bazel:9:1" name="//a:plain_test"/>
    <rule class="sh_test" location="/w/b/BUILD.bazel:1:1" name="//b:local_test">
        <list name="tags">
            <string value="no-sandbox"/>
            <string value="manual"/>
        </list>
    </rule>
    <rule class="sh_test" location="/w/b/BUILD.bazel:5:1" name="//b:tagged_test">
        <list name="tags">
            <string value="externally-named"/>
        </list>
    </rule>
</query>
"""


def stamp(lines):
    return "".join(f"2026-12-16T03:01:{i % 60:02d}.0000000Z {line}\n" for i, line in enumerate(lines))


def leg_log(lines):
    """A test leg's log: its part, a prepare-step image test, the ordinary run and the leg's own work line."""
    return stamp(lines)


A_LEG = [
    "ci-leg: test-x86_64 leg 1 runs 3 target(s):",
    "//pkg:image                                           PASSED in 10.0s",
    "Executed 1 out of 1 test: 1 test passes.",
    "INFO: Build completed successfully, 12 total actions",
    "//pkg:a_test                                 (cached) PASSED in 0.6s",
    "//pkg:b_test                                 \x1b[0m\x1b[32mPASSED\x1b[0m in 60.0s",
    "//pkg:sharded_test                                    PASSED in 30.0s",
    "  Stats over 3 runs: max = 30.0s, min = 10.0s, avg = 20.0s, dev = 8.2s",
    "Executed 2 out of 3 tests: 3 tests pass.",
    "ci-leg: test-x86_64 leg 1: the ordinary run exited 0; the verdict step judges its BEP",
    "ci-leg: test-x86_64 leg 1: predicted test work 100 s; actual executed test work 120.0 s; ordinary wall 130 s "
    "(test work is uncached execution summed across tests)",
]
B_LEG = [
    "ci-leg: test-x86_64 leg 1 runs 3 target(s):",
    "//pkg:image                                           PASSED in 12.0s",
    "Executed 1 out of 1 test: 1 test passes.",
    "//pkg:a_test                                 (cached) PASSED in 0.6s",
    "//pkg:b_test                                          PASSED in 30.0s",
    "//pkg:sharded_test                           (cached) PASSED in 30.0s",
    "  Stats over 3 runs: max = 30.0s, min = 10.0s, avg = 20.0s, dev = 8.2s",
    "Executed 1 out of 3 tests: 3 tests pass.",
    "ci-leg: test-x86_64 leg 1: the ordinary run exited 0; the verdict step judges its BEP",
    "ci-leg: test-x86_64 leg 1: predicted test work 100 s; actual executed test work 30.0 s; ordinary wall 40 s "
    "(test work is uncached execution summed across tests)",
]


def run_json(run_id, head, event="workflow_dispatch", branch="main", status="completed", conclusion="success",
             created="2026-12-16T02:00:00Z"):
    return {"id": run_id, "path": ".github/workflows/ci.yaml", "event": event, "status": status,
            "conclusion": conclusion, "created_at": created, "updated_at": "2026-12-16T03:10:00Z",
            "run_started_at": created, "run_attempt": 1, "head_sha": head, "head_branch": branch,
            "display_title": "CI"}


def job(job_id, name, started, completed, conclusion="success", runner="GitHub Actions 1"):
    return {"id": job_id, "name": name, "conclusion": conclusion, "created_at": started, "started_at": started,
            "completed_at": completed, "runner_name": runner, "steps": [], "run_attempt": 1}


def jobs_of(base):
    """The four jobs of a run: the targets job, one leg, ci-ok, and a skipped job that got no runner."""
    return {"total_count": 4, "jobs": [
        job(base + 1, "targets", "2026-12-16T02:01:00Z", "2026-12-16T02:02:30Z"),
        job(base + 2, "test-x86_64 (1)", "2026-12-16T02:03:00Z", "2026-12-16T03:04:00Z"),
        job(base + 3, "ci-ok", "2026-12-16T03:05:30Z", "2026-12-16T03:06:00Z"),
        job(base + 4, "pr-title", "2026-12-16T02:00:05Z", "2026-12-16T02:00:04Z", conclusion="skipped", runner=None),
    ]}


def fixture(tree_b="t" * 40):
    fx = {"rest": {}, "logs": {}, "graphql": {}, "remaining": 9000}
    for run_id, head, base, leg in ((1, "a" * 40, 100, A_LEG), (2, "b" * 40, 200, B_LEG)):
        fx["rest"][f"{RUNS}/{run_id}"] = run_json(run_id, head)
        fx["rest"][f"{RUNS}/{run_id}/jobs?filter=latest&per_page=100&page=1"] = jobs_of(base)
        fx["logs"][str(base + 1)] = stamp(["targets: selected 3 tests"])
        fx["logs"][str(base + 2)] = leg_log(leg)
        fx["logs"][str(base + 3)] = stamp(["ci-ok: every job passed"])
    fx["rest"][f"{COMMITS}/{'a' * 40}"] = {"tree": {"sha": "t" * 40}}
    fx["rest"][f"{COMMITS}/{'b' * 40}"] = {"tree": {"sha": tree_b}}
    return fx


class Reading(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix="ci-run-reading-test.")
        self.bin = os.path.join(self.tmp, "bin")
        os.makedirs(self.bin)
        for name, body in (("gh", FAKE_GH), ("bazel", FAKE_BAZEL)):
            path = os.path.join(self.bin, name)
            with open(path, "w") as fh:
                fh.write(body.replace("/usr/bin/env python3", sys.executable, 1))
            os.chmod(path, os.stat(path).st_mode | stat.S_IEXEC)
        self.cache = os.path.join(self.tmp, "cache")
        self.calls = os.path.join(self.tmp, "calls.jsonl")

    def tearDown(self):
        shutil.rmtree(self.tmp)

    def run_reading(self, fx, *args, script=SCRIPT, env=None):
        path = os.path.join(self.tmp, "fixture.json")
        with open(path, "w") as fh:
            json.dump(fx, fh)
        open(self.calls, "w").close()
        full = {**os.environ, "PATH": self.bin + os.pathsep + os.environ.get("PATH", ""), "FAKE_GH_FIXTURE": path,
                "FAKE_GH_CALLS": self.calls, **(env or {})}
        p = subprocess.run([sys.executable, "-B", script, *args], capture_output=True, text=True, env=full,
                           cwd=self.tmp)
        with open(self.calls) as fh:
            calls = [json.loads(line) for line in fh]
        return p, calls

    def read(self, fx, *runs, extra=()):
        return self.run_reading(fx, *[str(r) for r in runs], "--cache-dir", self.cache, *extra)

    # ------------------------------------------------------------------------------------------ one tree
    def test_one_tree_pair_counts_the_reruns(self):
        p, calls = self.read(fixture(), 1, 2)
        self.assertEqual(p.returncode, 0, p.stderr + p.stdout)
        out = p.stdout
        # Run 1: image 10 s, b 60 s, the sharded test's 3 runs avg 20 s; a_test from the cache.
        self.assertIn("**executed 3**, **2.2 test-minutes**; **cached 1**; no result 0.", out)
        # Run 2: image 12 s and b 30 s executed; a_test and the sharded test from the cache.
        self.assertIn("**executed 2**, **0.7 test-minutes**; **cached 2**; no result 0.", out)
        self.assertIn("- Trees: one tree, " + "t" * 40 + ".", out)
        self.assertIn("Reruns of an unchanged tree: **2 targets**. Run 2 executed again 2 of the 3 targets run 1 "
                      "executed, **0.7 test-minutes** in run 2 (1.2 in run 1).", out)
        self.assertIn("- `//pkg:b_test`: 0.5 min in run 2, 1.0 in run 1", out)
        # Created 02:00:00, ci-ok 03:06:00. Runner-minutes: 90 s -> 2, 61 min -> 61, 30 s -> 1; the skipped job none.
        self.assertIn("run created -> `ci-ok` **66.0 min**; queue entry -> `ci-ok` n/a.", out)
        self.assertIn("- Jobs: 4 listed, **3 started** (got a runner), **64 runner-minutes**.", out)
        self.assertIn("Longest executed test: `//pkg:b_test`, 1.0 min, in `test-x86_64 (1)`.", out)
        self.assertIn("1 of 1 legs agree", out)
        self.assertIn("- UNKNOWN: 0.", out)
        self.assertNotIn(["api", "rate_limit"], calls)
        self.assertFalse(any(c[-1].endswith("/104/logs") for c in calls), "the skipped job's log was asked for")
        # A second reading answers everything from the cache: a completed run's answers never change.
        again, calls = self.read(fixture(), 1, 2)
        self.assertEqual(again.stdout.split("\n")[4:], out.split("\n")[4:])
        self.assertEqual(calls, [])

    def test_two_trees_are_refused_as_unchanged(self):
        p, _ = self.read(fixture(tree_b="u" * 40), 1, 2)
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertIn("- Trees: two trees, " + "t" * 40 + " and " + "u" * 40 + ".", p.stdout)
        self.assertIn("Reruns of an unchanged tree: refused, the runs tested two trees", p.stdout)
        self.assertIn("Executed by both runs, each on its own tree: 2 of the 3 targets run 1 executed", p.stdout)
        self.assertNotIn("**2 targets**", p.stdout)

    # ------------------------------------------------------------------------------------------ UNKNOWN
    def assert_unknown(self, p, why):
        self.assertEqual(p.returncode, 1, p.stderr + p.stdout)
        self.assertIn("- Bazel test targets: UNKNOWN", p.stdout)
        self.assertIn(why, p.stdout)
        self.assertIn("- Targets executed in both: UNKNOWN", p.stdout)
        self.assertNotIn("executed 0", p.stdout)
        self.assertNotIn("Reruns of an unchanged tree", p.stdout)

    def test_a_log_github_holds_no_more_is_unknown_never_zero(self):
        fx = fixture()
        fx["log_errors"] = {"202": "gh: Not Found (HTTP 404)"}
        p, _ = self.read(fx, 1, 2)
        self.assert_unknown(p, "`test-x86_64 (1)` (202): GitHub holds no log of it (404 or 410)")
        self.assertIn("**executed 3**", p.stdout)   # run 1 is still read whole

    def test_a_refused_log_is_unknown(self):
        fx = fixture()
        fx["log_errors"] = {"202": "gh: the output holds terminal escape sequences; pass --allow-escape-sequences"}
        p, _ = self.read(fx, 1, 2)
        self.assert_unknown(p, "`test-x86_64 (1)` (202): its log was refused")

    def test_a_cut_log_is_unknown(self):
        fx = fixture()
        fx["logs"]["202"] = leg_log(B_LEG[:6])   # cut inside the ordinary run's summary
        p, _ = self.read(fx, 1, 2)
        self.assert_unknown(p, "with no `Executed N out of M tests` line after them (the log is cut)")
        self.assertIn("`test-x86_64 leg 1` ran its part, and its ordinary run has no end in the log", p.stdout)

    def test_a_summary_bazel_counts_otherwise_is_unknown(self):
        fx = fixture()
        fx["logs"]["202"] = leg_log([line.replace("Executed 1 out of 3", "Executed 2 out of 3") for line in B_LEG])
        p, _ = self.read(fx, 1, 2)
        self.assert_unknown(p, "a summary of 3 results, 1 executed, where Bazel's own line says `Executed 2 out of 3`")

    def test_an_unfinished_run_is_unknown_and_read_again_later(self):
        fx = fixture()
        fx["rest"][f"{RUNS}/2"] = run_json(2, "b" * 40, status="in_progress", conclusion=None)
        p, calls = self.read(fx, 2)
        self.assertEqual(p.returncode, 1)
        self.assertIn("- UNKNOWN: the run is in_progress; read it once it has completed.", p.stdout)
        self.assertFalse(any("jobs" in c[-1] for c in calls), "an unfinished run's jobs were read")
        p, calls = self.read(fixture(), 2)
        self.assertEqual(p.returncode, 0, p.stdout)
        self.assertIn(["api", "-i", f"{RUNS}/2"], calls)
        self.assertIn("**executed 2**", p.stdout)

    def test_the_budget_floor_stops_the_reading(self):
        fx = fixture()
        fx["remaining"] = 100
        p, calls = self.read(fx, 1, extra=("--floor", "5000"))
        self.assertEqual(p.returncode, 3, p.stdout + p.stderr)
        self.assertIn("stopped, the core budget is 100 calls, below the floor of 5000", p.stderr)
        self.assertEqual(len(calls), 1)
        self.assertNotIn(["api", "rate_limit"], calls)

    def test_a_pinned_copy_that_is_not_the_pinned_one_is_refused(self):
        root = os.path.join(self.tmp, "repo")
        os.makedirs(os.path.join(root, ".github", "scripts"))
        pinned = os.path.join(root, "tools", "bazelci", "cmd", "ci-test-results", "pinned")
        os.makedirs(pinned)
        shutil.copy(SCRIPT, os.path.join(root, ".github", "scripts"))
        with open(ci_run_reading.R1_COPY, "rb") as fh:
            data = fh.read()
        with open(os.path.join(pinned, "ci-reading-v23.py"), "wb") as fh:
            fh.write(data.replace(b'VERDICT = "ci-ok"', b'VERDICT = "ci-ko"', 1))
        p, calls = self.run_reading(fixture(), "1", "--cache-dir", self.cache,
                                    script=os.path.join(root, ".github", "scripts", "ci_run_reading.py"))
        self.assertEqual(p.returncode, 2, p.stdout + p.stderr)
        self.assertIn(f"not {ci_run_reading.R1_SHA256}, the one ci-test-results pins it at", p.stderr)
        self.assertEqual(calls, [])

    # ------------------------------------------------------------------------------------------ the queue
    def test_a_merge_group_runs_queue_entry_is_its_last_enqueue_before_it(self):
        fx = fixture()
        fx["rest"][f"{RUNS}/1"] = run_json(1, "a" * 40, event="merge_group",
                                           branch="gh-readonly-queue/main/pr-12-" + "c" * 40)
        events = [{"__typename": "AddedToMergeQueueEvent", "createdAt": t}
                  for t in ("2026-12-16T01:00:00Z", "2026-12-16T01:50:00Z", "2026-12-16T02:30:00Z")]
        pr = {"number": 12, "state": "MERGED", "mergedAt": "2026-12-16T03:07:00Z", "baseRefName": "main",
              "headRefName": "fix/x", "reviews": {"nodes": []}, "commits": {"nodes": []},
              "timelineItems": {"pageInfo": {"hasNextPage": False, "endCursor": None}, "nodes": events}}
        fx["graphql"]["p12:pullRequest(number:12)"] = {"data": {"repository": {"p12": pr},
                                                                "rateLimit": {"remaining": 4000, "cost": 1}}}
        p, _ = self.read(fx, 1)
        self.assertEqual(p.returncode, 0, p.stdout)
        self.assertIn("- Queue entry: #12 entered GitHub's merge queue at 2026-12-16T01:50:00Z.", p.stdout)
        self.assertIn("run created -> `ci-ok` **66.0 min**; queue entry -> `ci-ok` **76.0 min**.", p.stdout)

    # ------------------------------------------------------------------------------------------ external tests
    def external_log(self, env=None):
        repo = os.path.join(self.tmp, "checkout")
        os.makedirs(repo)
        git = ["git", "-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"]
        subprocess.run([*git, "init", "-q"], check=True)
        subprocess.run([*git, "commit", "-q", "--allow-empty", "-m", "c"], check=True)
        commit = subprocess.run([*git, "rev-parse", "HEAD"], capture_output=True, text=True, check=True).stdout.strip()
        xml = os.path.join(self.tmp, "query.xml")
        with open(xml, "w") as fh:
            fh.write(QUERY_XML)
        full = {**os.environ, "BAZEL": os.path.join(self.bin, "bazel"), "FAKE_BAZEL_XML": xml, **(env or {})}
        p = subprocess.run([sys.executable, "-B", SCRIPT, "--external-query"], capture_output=True, text=True,
                           env=full, cwd=repo)
        log = os.path.join(self.tmp, "job.log")
        with open(log, "w") as fh:
            fh.write("query: start\n" + p.stdout + "== Job done\n")
        return p, commit, log

    def test_external_query_and_its_reading(self):
        p, commit, log = self.external_log()
        self.assertEqual(p.returncode, 0, p.stdout + p.stderr)
        self.assertIn(f"commit {commit}\n", p.stdout)
        self.assertIn('test //a:net_test ["external","requires-network"]\n', p.stdout)
        self.assertIn("test //a:plain_test []\n", p.stdout)
        r, _ = self.run_reading({"rest": {}}, "--commit", commit[:8], "--external-log", log)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn("- Tests: 4. **External: 2**", r.stdout)
        self.assertIn("`external` 1, `requires-network` 1, `no-sandbox` 1. Of the 2, tagged `manual`: 1;", r.stdout)
        self.assertIn("- `//a:net_test`: external, requires-network", r.stdout)
        self.assertIn("- `//b:local_test`: no-sandbox, manual", r.stdout)
        self.assertNotIn("//b:tagged_test", r.stdout.split("External: 2")[1])
        runner = os.path.join(self.bin, "runner")
        with open(runner, "w") as fh:
            fh.write(f"#!/bin/sh\ntest \"$1\" = {commit[:8]} || exit 9\ncat {log}\n")
        os.chmod(runner, 0o755)
        r, _ = self.run_reading({"rest": {}}, "--commit", commit[:8], "--external-runner", runner)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn(f"from the runner `{runner}` (exit 0)", r.stdout)
        self.assertIn("**External: 2**", r.stdout)

    def assert_refused(self, commit, log, why):
        r, _ = self.run_reading({"rest": {}}, "--commit", commit, "--external-log", log)
        self.assertEqual(r.returncode, 1, r.stdout + r.stderr)
        self.assertIn("- External tests: UNKNOWN, the query's output from the log", r.stdout)
        self.assertIn(why, r.stdout)
        self.assertNotIn("External: ", r.stdout.replace("External tests: UNKNOWN", ""))

    def test_an_external_block_of_another_commit_is_refused(self):
        _, commit, log = self.external_log()
        self.assert_refused("0" * 40, log, f"the block is of commit {commit}, not {'0' * 40}")

    def test_a_cut_external_block_is_refused(self):
        _, commit, log = self.external_log()
        with open(log) as fh:
            text = fh.read()
        with open(log, "w") as fh:
            fh.write(text.split(ci_run_reading.BLOCK_END)[0])
        self.assert_refused(commit, log, "the block has no end line: the output is cut")

    def test_an_external_block_whose_count_disagrees_is_refused(self):
        _, commit, log = self.external_log()
        with open(log) as fh:
            text = fh.read()
        with open(log, "w") as fh:
            fh.write("".join(line for line in text.splitlines(True) if not line.startswith("test //a:plain_test")))
        self.assert_refused(commit, log, "its tests line says 4, its end line 4, and it holds 3 test lines")

    def test_a_failed_query_prints_no_block_and_is_refused(self):
        p, commit, log = self.external_log(env={"FAKE_BAZEL_FAIL": "1"})
        self.assertEqual(p.returncode, 1)
        self.assertNotIn(ci_run_reading.BLOCK_BEGIN, p.stdout)
        self.assert_refused(commit, log, f"{ci_run_reading.BLOCK_FAILED}: bazel query exited 7 at {commit}")

    def test_the_external_count_never_runs_the_query_here(self):
        r, calls = self.run_reading({"rest": {}}, "--commit", "0ba29150")
        self.assertEqual(r.returncode, 2)
        self.assertIn("runs on the build cluster, never here", r.stderr)


class ParseLog(unittest.TestCase):
    def parse(self, lines):
        return ci_run_reading.parse_log(stamp(lines).splitlines(True))

    def test_statuses(self):
        got = self.parse([
            "//a:flaky_test                         FLAKY, failed in 1 out of 2 in 4.5s",
            "  Stats over 2 runs: max = 4.5s, min = 1.5s, avg = 3.0s, dev = 1.5s",
            "//a:failed_test                        FAILED in 2.0s",
            "  /home/runner/.cache/bazel/execroot/_main/bazel-out/k8-fastbuild/testlogs/a/failed_test/test.log",
            "//a:timeout_test                       TIMEOUT in 300.0s",
            "//a:nostatus_test                      NO STATUS",
            "//a:broken_test                        FAILED TO BUILD",
            "@@other+//x:remote_test       (cached) PASSED in 1.0s",
            "Executed 3 out of 6 tests: 1 test passes, 2 fail locally, 1 was skipped and 2 fail to build.",
        ])
        self.assertEqual(got["problems"], [])
        by = {r["label"]: r for r in got["results"]}
        self.assertEqual((by["//a:flaky_test"]["seconds"], by["//a:flaky_test"]["longest"]), (6.0, 4.5))
        self.assertEqual(by["//a:failed_test"]["seconds"], 2.0)
        self.assertEqual(by["//a:timeout_test"]["seconds"], 300.0)
        self.assertIsNone(by["//a:nostatus_test"]["seconds"])
        self.assertIsNone(by["//a:broken_test"]["seconds"])
        self.assertTrue(by["@@other+//x:remote_test"]["cached"])

    def test_a_line_of_test_output_is_no_result(self):
        got = self.parse(["// a comment that a test printed, PASSED in its prose", "Executed 0 out of 0 tests: ok."])
        self.assertEqual(got["results"], [])
        self.assertEqual(got["problems"], [])

    def test_the_leg_control_reads_the_ordinary_run(self):
        got = self.parse(A_LEG)
        self.assertEqual(got["legs"], [{"leg": "test-x86_64 leg 1", "runs": 4, "reported": 120.0, "parsed": 120.0}])
        unknown = self.parse([line.replace("work 120.0 s", "work unknown s") for line in A_LEG])
        self.assertIsNone(unknown["legs"][0]["reported"])


if __name__ == "__main__":
    unittest.main()

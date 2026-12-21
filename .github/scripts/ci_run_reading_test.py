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


def stamp(lines, whole=True):
    """A job's log as GitHub serves it: the runner's first line, the lines, and, for a whole log, the runner's last
    lines."""
    framed = ["Current runner version: '2.338.2'", *lines]
    if whole:
        framed += ["Cleaning up orphan processes", "Terminate orphan process: pid (2536) (java.lang=ALL-UNNAMED)"]
    return "\ufeff" + "".join(f"2026-12-16T03:01:{i % 60:02d}.0000000Z {line}\n" for i, line in enumerate(framed))


def step(name):
    return f'##[group]Run bash .github/scripts/ci-leg.sh {name} "$GITHUB_JOB" "1"'


def leg_lines(image_seconds, ordinary, work, daily=None):
    """A test leg's log, step by step: its part, the prepare step's image test, the ordinary run, a scheduled run's
    daily step when given, and the verdict step's work line."""
    lines = [step("restores"), "ci-leg: test-x86_64 leg 1: empty=false go-envoy-infra=false",
             step("validate"), "ci-leg: test-x86_64 leg 1 runs 3 target(s):",
             step("prepare"),
             "ci-leg: test-x86_64 leg 1: building the image ENVOY_SMOKE_IMAGE=smoke:1 (//pkg:image), for:",
             f"//pkg:image                                           PASSED in {image_seconds}s",
             "Executed 1 out of 1 test: 1 test passes.",
             step("service"),
             step("ordinary"), "INFO: Build completed successfully, 12 total actions", *ordinary,
             "ci-leg: test-x86_64 leg 1: the ordinary run exited 0; the verdict step judges its BEP",
             step("evidence")]
    if daily is not None:
        lines += [step("daily"), *daily]
    return lines + [step("verdict"), f"ci-leg: test-x86_64 leg 1: predicted test work 100 s; actual executed test work "
                                     f"{work} s; ordinary wall 130 s (test work is uncached execution summed across tests)"]


A_ORDINARY = [
    "//pkg:a_test                                 (cached) PASSED in 0.6s",
    "//pkg:b_test                                 \x1b[0m\x1b[32mPASSED\x1b[0m in 60.0s",
    "//pkg:sharded_test                                    PASSED in 30.0s",
    "  Stats over 3 runs: max = 30.0s, min = 10.0s, avg = 20.0s, dev = 8.2s",
    "Executed 2 out of 3 tests: 3 tests pass.",
]
B_ORDINARY = [
    "//pkg:a_test                                 (cached) PASSED in 0.6s",
    "//pkg:b_test                                          PASSED in 30.0s",
    "//pkg:sharded_test                           (cached) PASSED in 30.0s",
    "  Stats over 3 runs: max = 30.0s, min = 10.0s, avg = 20.0s, dev = 8.2s",
    "Executed 1 out of 3 tests: 3 tests pass.",
]
A_LEG = leg_lines("10.0", A_ORDINARY, "120.0")
B_LEG = leg_lines("12.0", B_ORDINARY, "30.0")


def run_json(run_id, head, event="workflow_dispatch", branch="main", status="completed", conclusion="success",
             created="2026-12-16T02:00:00Z", attempt=1, updated="2026-12-16T03:10:00Z"):
    return {"id": run_id, "path": ".github/workflows/ci.yaml", "event": event, "status": status,
            "conclusion": conclusion, "created_at": created, "updated_at": updated,
            "run_started_at": created, "run_attempt": attempt, "head_sha": head, "head_branch": branch,
            "display_title": "CI"}


def job(job_id, name, started, completed, conclusion="success", runner="GitHub Actions 1"):
    return {"id": job_id, "name": name, "conclusion": conclusion, "created_at": started, "started_at": started,
            "completed_at": completed, "runner_name": runner, "steps": [], "run_attempt": 1}


def jobs_of(base, ci_ok="success"):
    """The four jobs of a run: the targets job, one leg, ci-ok, and a skipped job that got no runner."""
    return {"total_count": 4, "jobs": [
        job(base + 1, "targets", "2026-12-16T02:01:00Z", "2026-12-16T02:02:30Z"),
        job(base + 2, "test-x86_64 (1)", "2026-12-16T02:03:00Z", "2026-12-16T03:04:00Z"),
        job(base + 3, "ci-ok", "2026-12-16T03:05:30Z", "2026-12-16T03:06:00Z", conclusion=ci_ok),
        job(base + 4, "pr-title", "2026-12-16T02:00:05Z", "2026-12-16T02:00:04Z", conclusion="skipped", runner=None),
    ]}


def add_run(fx, run_id, head, base, leg, tree="t" * 40, **run):
    fx["rest"][f"{RUNS}/{run_id}"] = run_json(run_id, head, **run)
    fx["rest"][f"{RUNS}/{run_id}/jobs?filter=latest&per_page=100&page=1"] = jobs_of(base)
    fx["rest"][f"{COMMITS}/{head}"] = {"tree": {"sha": tree}}
    fx["logs"][str(base + 1)] = stamp(["##[group]Run python3 .github/scripts/ci-targets/targets.py select",
                                       "targets: selected 3 tests"])
    fx["logs"][str(base + 2)] = stamp(leg)
    fx["logs"][str(base + 3)] = stamp(["ci-ok: every job passed"])


def fixture(tree_b="t" * 40):
    fx = {"rest": {}, "logs": {}, "graphql": {}, "remaining": 9000}
    add_run(fx, 1, "a" * 40, 100, A_LEG)
    add_run(fx, 2, "b" * 40, 200, B_LEG, tree=tree_b)
    return fx


def timeline(number, *entered):
    pr = {"number": number, "state": "MERGED", "mergedAt": "2026-12-16T03:07:00Z", "baseRefName": "main",
          "headRefName": "fix/x", "reviews": {"nodes": []}, "commits": {"nodes": []},
          "timelineItems": {"pageInfo": {"hasNextPage": False, "endCursor": None},
                            "nodes": [{"__typename": "AddedToMergeQueueEvent", "createdAt": t} for t in entered]}}
    return {f"p{number}:pullRequest(number:{number})": {"data": {"repository": {f"p{number}": pr},
                                                                 "rateLimit": {"remaining": 4000, "cost": 1}}}}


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
        # A second reading of unchanged runs reads each run anew (a run can be re-run) and nothing else.
        again, calls = self.read(fixture(), 1, 2)
        self.assertEqual(again.stdout.split("\n")[4:], out.split("\n")[4:])
        self.assertEqual(calls, [["api", "-i", f"{RUNS}/1"], ["api", "-i", f"{RUNS}/2"]])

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
        # The gone log is asked for again by the next reading, which reads it once GitHub serves it.
        p, calls = self.read(fixture(), 1, 2)
        self.assertEqual(p.returncode, 0, p.stdout)
        self.assertTrue(any(c[-1].endswith("/jobs/202/logs") for c in calls), calls)
        self.assertIn("Reruns of an unchanged tree: **2 targets**", p.stdout)

    def test_a_refused_log_is_unknown(self):
        fx = fixture()
        fx["log_errors"] = {"202": "gh: the output holds terminal escape sequences; pass --allow-escape-sequences"}
        p, _ = self.read(fx, 1, 2)
        self.assert_unknown(p, "`test-x86_64 (1)` (202): its log was refused")

    def test_a_cut_log_is_unknown(self):
        fx = fixture()
        cut = B_LEG[:B_LEG.index(B_ORDINARY[2])]   # inside the ordinary run's summary
        fx["logs"]["202"] = stamp(cut, whole=False)
        p, _ = self.read(fx, 1, 2)
        self.assert_unknown(p, "with no `Executed N out of M tests` line after them (the log is cut)")
        self.assertIn("`test-x86_64 leg 1`'s ordinary run has no end in the log (the log is cut)", p.stdout)
        self.assertIn("the log does not end with the runner's `Cleaning up orphan processes` (the log is cut)", p.stdout)

    def test_an_empty_log_is_unknown_never_zero(self):
        fx = fixture()
        fx["logs"]["202"] = ""   # GitHub answered 200 with no byte
        p, _ = self.read(fx, 1, 2)
        self.assert_unknown(p, "`test-x86_64 (1)` (202): the log does not begin with the runner's `Current runner "
                               "version` line, so it is empty or not a job's whole log")

    def test_a_log_cut_before_its_leg_names_its_part_is_unknown_never_zero(self):
        fx = fixture()
        fx["logs"]["202"] = stamp(B_LEG[:B_LEG.index(step("validate"))], whole=False)
        p, _ = self.read(fx, 1, 2)
        self.assert_unknown(p, "`test-x86_64 (1)` (202): the log does not end with the runner's `Cleaning up orphan "
                               "processes` (the log is cut)")

    def test_a_summary_bazel_counts_otherwise_is_unknown(self):
        fx = fixture()
        fx["logs"]["202"] = stamp([line.replace("Executed 1 out of 3", "Executed 2 out of 3") for line in B_LEG])
        p, _ = self.read(fx, 1, 2)
        self.assert_unknown(p, "a summary of 3 results, 1 executed, where Bazel's own line says `Executed 2 out of 3`")

    def test_an_ordinary_run_bazel_stopped_in_is_unknown_never_zero(self):
        fx = fixture()
        fx["logs"]["202"] = stamp(leg_lines("12.0", ["Server terminated abruptly (error code: 14)"],
                                            "25.0 (partial BEP)"))
        p, _ = self.read(fx, 1, 2)
        self.assert_unknown(p, "`test-x86_64 leg 1`'s ordinary run ended with no test summary")

    def test_a_leg_whose_ordinary_step_did_not_run_is_unknown(self):
        fx = fixture()
        fx["logs"]["202"] = stamp(B_LEG[:B_LEG.index(step("service"))])
        p, _ = self.read(fx, 1, 2)
        self.assert_unknown(p, "`test-x86_64 leg 1` ran its part, and the log holds no ordinary run of it")

    def test_a_prepare_step_that_tested_an_image_and_printed_no_summary_is_unknown(self):
        fx = fixture()
        image = B_LEG.index(step("prepare")) + 2   # the image test's summary, after the leg's building line
        self.assertTrue(B_LEG[image].startswith("//pkg:image "), B_LEG[image])
        fx["logs"]["202"] = stamp(B_LEG[:image] + B_LEG[image + 2:])
        p, _ = self.read(fx, 1, 2)
        self.assert_unknown(p, "`test-x86_64 leg 1`'s prepare step tested 1 images and printed 0 test summaries")

    def test_a_leg_with_an_empty_part_owes_no_summary(self):
        fx = fixture()
        empty = "ci-leg: test-x86_64 leg 1: a validated empty part"
        fx["logs"]["202"] = stamp([
            step("restores"), "ci-leg: test-x86_64 leg 1: an empty part, so the leg skips its restores, installs and "
                              "setup (empty=true)",
            step("validate"), "ci-leg: test-x86_64 leg 1: origin/main is the change base " + "e" * 40,
            f"{empty} (selection.json abc); the leg runs no test and passes",
            step("prepare"), f"{empty}, so prepare runs nothing",
            step("service"), f"{empty}, so service runs nothing",
            step("ordinary"), f"{empty}, so ordinary runs nothing",
            "ci-leg: test-x86_64 leg 1: predicted test work 0 s; actual executed test work 0 s; ordinary wall 0 s "
            "(empty part)",
            step("daily"), f"{empty}, so daily runs nothing",
            step("verdict"), "ci-leg: test-x86_64 leg 1: PASS, a validated empty part (selection.json abc)"])
        p, _ = self.read(fx, 1, 2)
        self.assertEqual(p.returncode, 0, p.stdout)
        self.assertIn("**executed 0**, **0.0 test-minutes**; **cached 0**; no result 0.", p.stdout)
        self.assertIn("Reruns of an unchanged tree: **0 targets**.", p.stdout)

    def test_a_fresh_run_counts_and_a_cut_one_is_unknown(self):
        fx = fixture()
        fresh = ["//pkg:b_test                                          PASSED in 31.0s",
                 "Executed 1 out of 1 test: 1 test passes.",
                 "ci-leg: test-x86_64 leg 1: the run from nothing exited 0 and the comparator 0; the verdict step judges both"]
        fx["logs"]["102"] = stamp(leg_lines("10.0", A_ORDINARY, "120.0", daily=fresh))
        p, _ = self.read(fx, 1)
        self.assertEqual(p.returncode, 0, p.stdout)
        self.assertIn("**executed 3** (4 executions), **2.7 test-minutes**", p.stdout)
        # A job's log never changes once its run has ended, so each variant below is read from an empty cache.
        shutil.rmtree(self.cache)
        fx["logs"]["102"] = stamp(leg_lines("10.0", A_ORDINARY, "120.0", daily=["[12 / 20] Testing //pkg:b_test",
                                                                                 "##[error]The operation was canceled."]))
        p, _ = self.read(fx, 1)
        self.assertEqual(p.returncode, 1, p.stdout)
        self.assertIn("`test-x86_64 leg 1`'s daily step has no end in the log (the log is cut)", p.stdout)
        shutil.rmtree(self.cache)
        fx["logs"]["102"] = stamp(leg_lines("10.0", A_ORDINARY, "120.0", daily=[
            "ci-leg: test-x86_64 leg 1: the daily set is empty, so no run from nothing and no comparison"]))
        p, _ = self.read(fx, 1)
        self.assertEqual(p.returncode, 0, p.stdout)
        self.assertIn("**executed 3**, **2.2 test-minutes**", p.stdout)

    def test_a_rerun_of_a_read_run_is_read(self):
        fx = fixture()
        p, _ = self.read(fx, 1)
        self.assertIn("attempt 1, completed success", p.stdout)
        fx["rest"][f"{RUNS}/1"] = run_json(1, "a" * 40, attempt=2, conclusion="failure", updated="2026-12-16T04:00:00Z")
        rerun = jobs_of(100, ci_ok="failure")
        rerun["jobs"] = rerun["jobs"][:2] + [job(110, "ci-ok", "2026-12-16T03:50:00Z", "2026-12-16T03:51:00Z",
                                                 conclusion="failure")]
        rerun["total_count"] = 3
        fx["rest"][f"{RUNS}/1/jobs?filter=all&per_page=100&page=1"] = rerun
        fx["logs"]["110"] = stamp(["ci-ok: a job failed"])
        p, calls = self.read(fx, 1)
        self.assertEqual(p.returncode, 0, p.stdout)
        self.assertIn("attempt 2, completed failure", p.stdout)
        self.assertIn("- `ci-ok` failed at 2026-12-16T03:51:00Z, run created -> that failure 111.0 min; no `ci-ok` "
                      "success.", p.stdout)
        self.assertIn(["api", "-i", f"{RUNS}/1/jobs?filter=all&per_page=100&page=1"], calls)
        # A third reading of the unchanged re-run keeps its jobs' pages.
        p, calls = self.read(fx, 1)
        self.assertEqual(calls, [["api", "-i", f"{RUNS}/1"]])

    def test_a_run_with_no_ci_ok_result_is_unknown(self):
        fx = fixture()
        fx["rest"][f"{RUNS}/1/jobs?filter=latest&per_page=100&page=1"] = jobs_of(100, ci_ok="skipped")
        p, _ = self.read(fx, 1)
        self.assertEqual(p.returncode, 1, p.stdout)
        self.assertIn("- `ci-ok`: UNKNOWN, no `ci-ok` job completed with success or failure.", p.stdout)

    def test_only_ci_ok_and_its_dispatch_name_are_the_verdict(self):
        # A pull request's run that tested nothing posts its verdict under a name the gate gives it, such as
        # `ci-ok (not tested: …)`, which passes without judging a job, so it is no `ci-ok` result.
        for case, name, want in (("gate", "ci-ok (not tested: needs an approving review at this head)",
                                  "- `ci-ok`: UNKNOWN, no `ci-ok` job completed with success or failure."),
                                 ("dispatch", "ci-ok (dispatch)",
                                  "- `ci-ok (dispatch)` succeeded at 2026-12-16T03:06:00Z")):
            with self.subTest(name=name):
                fx = fixture()
                fx["rest"][f"{RUNS}/1/jobs?filter=latest&per_page=100&page=1"]["jobs"][2]["name"] = name
                p, _ = self.run_reading(fx, "1", "--cache-dir", os.path.join(self.tmp, case))
                self.assertIn(want, p.stdout)

    def test_jobs_pages_short_of_their_count_are_unknown(self):
        fx = fixture()
        fx["rest"][f"{RUNS}/1/jobs?filter=latest&per_page=100&page=1"]["total_count"] = 5
        fx["rest"][f"{RUNS}/1/jobs?filter=latest&per_page=100&page=2"] = {"total_count": 5, "jobs": []}
        p, _ = self.read(fx, 1)
        self.assertEqual(p.returncode, 1, p.stdout)
        self.assertIn("- UNKNOWN: its jobs: GitHub's pages of its jobs hold 4 of the 5 it counts.", p.stdout)
        self.assertNotIn("runner-minutes", p.stdout)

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
    def test_a_merge_queue_runs_entry_is_its_last_enqueue_before_it(self):
        fx = fixture()
        fx["rest"][f"{RUNS}/1"] = run_json(1, "a" * 40, event="merge_group",
                                           branch="gh-readonly-queue/main/pr-12-" + "c" * 40)
        fx["graphql"] = timeline(12, "2026-12-16T01:00:00Z", "2026-12-16T01:50:00Z", "2026-12-16T02:30:00Z")
        p, _ = self.read(fx, 1)
        self.assertEqual(p.returncode, 0, p.stdout)
        self.assertIn("- Queue entry: #12 entered GitHub's merge queue at 2026-12-16T01:50:00Z.", p.stdout)
        self.assertIn("run created -> `ci-ok` **66.0 min**; queue entry -> `ci-ok` **76.0 min**.", p.stdout)
        # A replacement run dispatched on the queue's branch is the same entry's.
        fx["rest"][f"{RUNS}/1"]["event"] = "workflow_dispatch"
        p, _ = self.read(fx, 1)
        self.assertIn("queue entry -> `ci-ok` **76.0 min**.", p.stdout)

    def test_a_timeline_is_read_anew_for_each_run(self):
        fx = fixture()
        branch = "gh-readonly-queue/main/pr-12-" + "c" * 40
        fx["rest"][f"{RUNS}/1"] = run_json(1, "a" * 40, event="merge_group", branch=branch)
        fx["graphql"] = timeline(12, "2026-12-16T01:00:00Z")
        p, _ = self.read(fx, 1)
        self.assertIn("queue entry -> `ci-ok` **126.0 min**.", p.stdout)
        # #12 was removed and entered again at 01:55; the run of its new group was created at 02:00.
        add_run(fx, 3, "d" * 40, 300, B_LEG, event="merge_group", branch=branch)
        fx["graphql"] = timeline(12, "2026-12-16T01:00:00Z", "2026-12-16T01:55:00Z")
        p, _ = self.read(fx, 3)
        self.assertIn("- Queue entry: #12 entered GitHub's merge queue at 2026-12-16T01:55:00Z.", p.stdout)
        self.assertIn("queue entry -> `ci-ok` **71.0 min**.", p.stdout)

    def test_a_queue_entry_that_cannot_be_found_is_unknown(self):
        fx = fixture()
        fx["rest"][f"{RUNS}/1"] = run_json(1, "a" * 40, event="merge_group",
                                           branch="gh-readonly-queue/main/pr-12-" + "c" * 40)
        fx["graphql"] = timeline(12, "2026-12-16T02:30:00Z")   # only after the run's creation
        p, _ = self.read(fx, 1)
        self.assertEqual(p.returncode, 1, p.stdout)
        self.assertIn("- Queue entry: UNKNOWN: #12 has no enqueue before the run's creation.", p.stdout)
        self.assertIn("queue entry -> `ci-ok` UNKNOWN.", p.stdout)

    def test_a_merge_train_runs_entry_is_not_read(self):
        fx = fixture()
        fx["rest"][f"{RUNS}/1"] = run_json(1, "a" * 40, branch="force-march/gM1")
        p, calls = self.read(fx, 1)
        self.assertEqual(p.returncode, 0, p.stdout)
        self.assertIn("- Queue entry: not read: a merge-train group run's entry is a line on the train's issue", p.stdout)
        self.assertIn("run created -> `ci-ok` **66.0 min**; queue entry -> `ci-ok` not read.", p.stdout)
        self.assertFalse(any(c[:2] == ["api", "graphql"] for c in calls))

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

    def test_an_empty_enumeration_is_unknown_never_zero(self):
        _, commit, log = self.external_log()
        with open(log) as fh:
            text = fh.read()
        empty = [line for line in text.splitlines(True) if not line.startswith("test //")]
        with open(log, "w") as fh:
            fh.write("".join(empty).replace("tests 4\n", "tests 0\n").replace(f"{ci_run_reading.BLOCK_END} 4",
                                                                            f"{ci_run_reading.BLOCK_END} 0"))
        self.assert_refused(commit, log, f"the query named no test of `tests(//...)` at {commit}, so it enumerated "
                                         "nothing, and the repository's tests could not be counted")
        xml = os.path.join(self.tmp, "empty.xml")
        with open(xml, "w") as fh:
            fh.write('<?xml version="1.1" encoding="UTF-8" standalone="no"?>\n<query version="2">\n</query>\n')
        p = subprocess.run([sys.executable, "-B", SCRIPT, "--external-query"], capture_output=True, text=True,
                           cwd=os.path.join(self.tmp, "checkout"),
                           env={**os.environ, "BAZEL": os.path.join(self.bin, "bazel"), "FAKE_BAZEL_XML": xml})
        self.assertEqual(p.returncode, 1, p.stdout)
        self.assertNotIn(ci_run_reading.BLOCK_BEGIN, p.stdout)
        self.assertIn(f"{ci_run_reading.BLOCK_FAILED}: bazel query 'tests(//...)' named no test at {commit}", p.stdout)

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

    def test_configurations_and_partly_cached_shards(self):
        got = self.parse([
            "//a:two_test (k8-fastbuild)                     PASSED in 2.0s",
            "//a:two_test (k8-opt) (cached) PASSED in 3.0s",
            "//a:sharded_test                     (3/4 cached) PASSED in 9.0s",
            "  Stats over 4 runs: max = 9.0s, min = 1.0s, avg = 4.0s, dev = 3.0s",
            "Executed 2 out of 3 tests: 3 tests pass.",
        ])
        by = {r["label"]: r for r in got["results"]}
        self.assertEqual(sorted(by), ["//a:sharded_test", "//a:two_test (k8-fastbuild)", "//a:two_test (k8-opt)"])
        self.assertFalse(by["//a:two_test (k8-fastbuild)"]["cached"])
        self.assertTrue(by["//a:two_test (k8-opt)"]["cached"])
        self.assertEqual(got["problems"], ["`//a:sharded_test` had 3 of its 4 runs served from the cache, and Bazel's "
                                           "summary gives no seconds for the runs it executed"])

    def test_tests_bazel_skipped_listing_are_counted_by_bazel_alone(self):
        lines = [f"//a:broken{i}_test                        FAILED TO BUILD" for i in range(5)]
        got = self.parse(lines + ["(Skipping other failed to build tests)",
                                  "Executed 0 out of 7 tests: 7 fail to build."])
        self.assertEqual((got["problems"], got["unlisted"]), ([], 2))
        got = self.parse(lines + ["Executed 0 out of 7 tests: 7 fail to build."])
        self.assertEqual(got["problems"], ["a summary of 5 results, 0 executed, where Bazel's own line says "
                                           "`Executed 0 out of 7`"])

    def test_a_failed_tests_own_log_is_not_read(self):
        got = self.parse([
            "==================== Test output for //a:b_test:",
            "=" * 70,
            "//a:fake_test                          PASSED in 999.0s",
            "Executed 1 out of 1 test: 1 test passes.",
            "##[group]Run bash .github/scripts/ci-leg.sh ordinary x 1",
            "=" * 80,
            "//a:b_test                             FAILED in 2.0s",
            "Executed 1 out of 1 test: 1 fails locally.",
        ])
        self.assertEqual([r["label"] for r in got["results"]], ["//a:b_test"])
        self.assertEqual((got["summaries"], got["problems"]), (1, []))

    def test_a_rule_glued_to_a_tests_last_line_ends_its_log(self):
        region = ["==================== Test output for //a:t:", "FAIL: the last output had no newline" + "=" * 80]
        summary = ["//a:t                                  FAILED in 1.0s",
                   "//a:u                                  PASSED in 9.0s",
                   "Executed 2 out of 2 tests: 1 test passes and 1 fails locally."]
        got = self.parse(region + summary)
        self.assertEqual(([r["label"] for r in got["results"]], got["problems"]), (["//a:t", "//a:u"], []))
        got = self.parse(region[:1] + ["FAIL: and the log stops here"] + summary)
        self.assertEqual((got["results"], got["problems"]),
                         ([], ["a failed test's own log has no end in the job's log (Bazel's closing rule never came)"]))

    def test_a_bazel_test_that_ran_tests_owes_a_summary_in_any_job(self):
        # The order Bazel 8 prints: test progress while the tests run, then what it found, then the summary.
        run = ["##[group]Run ./.github/actions/bazel-test",
               "[1,204 / 1,210] 1 / 2 tests; Testing //a:two_test; 5s remote-cache, linux-sandbox",
               "INFO: Found 2 test targets...",
               "//a:one_test                           PASSED in 1.0s",
               "//a:two_test                           PASSED in 6.0s",
               "Executed 2 out of 2 tests: 2 tests pass."]
        owed = ["a `bazel test` printed no test summary after it began its step or showed a test (Bazel stopped "
                "before printing one, or the log is cut)"]
        self.assertEqual(self.parse(run + ["##[group]Run the next step"])["problems"], [])
        crashed = run[:2] + ["Server terminated abruptly (error code: 14)", "##[group]Run the next step"]
        self.assertEqual(self.parse(crashed)["problems"], owed)
        self.assertEqual(self.parse(run[:3])["problems"], owed)
        self.assertEqual(self.parse(["[10 / 12] Compiling a.go; 3s linux-sandbox", "INFO: Found 3 targets...",
                                     "INFO: Build completed successfully"])["problems"], [])

    def test_a_step_whose_script_is_a_bazel_test_owes_a_summary(self):
        owed = ["a `bazel test` printed no test summary after it began its step or showed a test (Bazel stopped "
                "before printing one, or the log is cut)"]
        step = "##[group]Run bazel test --config=ci --test_env=HOME //docs/site:typecheck //docs/site:build"
        whole = [step, "//docs/site:build                      PASSED in 3.0s",
                 "//docs/site:typecheck                  PASSED in 2.0s", "Executed 2 out of 2 tests: 2 tests pass.",
                 "##[group]Run the next step"]
        self.assertEqual(self.parse(whole)["problems"], [])
        # Stopped in analysis, before any line of a test: none ran, and what the cache holds of them is not known.
        stopped = [step, "ERROR: //docs/site:build: no such attribute 'srcz'",
                   "ERROR: Build did NOT complete successfully", "##[group]Run the next step"]
        self.assertEqual(self.parse(stopped)["problems"], owed)
        self.assertEqual(self.parse(["##[group]Run bazel build //docs/site:build", "INFO: Build completed successfully",
                                     "##[group]Run the next step"])["problems"], [])

    def test_the_docker_canary_step_owes_a_summary_before_bazel_prints_a_test(self):
        step = '##[group]Run bash .github/scripts/ci-leg.sh docker-canary "$GITHUB_JOB" "1"'
        following = "##[group]Run the next step"
        self.assertEqual(self.parse([step, "ERROR: Build did NOT complete successfully", following])["problems"],
                         ["a `bazel test` printed no test summary after it began its step or showed a test "
                          "(Bazel stopped before printing one, or the log is cut)"])
        whole = [step, "//packages/envoy/internal/dockercanary:dockercanary_test PASSED in 3.0s",
                 "Executed 1 out of 1 test: 1 test passes.", following]
        self.assertEqual(self.parse(whole)["problems"], [])


if __name__ == "__main__":
    unittest.main()

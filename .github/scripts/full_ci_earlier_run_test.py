import http.server
import importlib.util
import io
from contextlib import redirect_stdout
from pathlib import Path
import tempfile
import threading
import time
import unittest
from unittest import mock
import urllib.error
import urllib.parse

SCRIPT = Path(__file__).with_name("full-ci-earlier-run.py")
SPEC = importlib.util.spec_from_file_location("full_ci_earlier_run", SCRIPT)
earlier = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(earlier)

HEAD = "a" * 40
OTHER = "b" * 40
MERGE = "c" * 40
OTHER_MERGE = "d" * 40
REPOSITORY = "owner/repo"
FINDER = "Find an earlier Full CI run"
CALLER = "Larger package tests"
PARTS = 3
PREPARE = f"{CALLER} (part 1 of {PARTS}) / prepare-packages"


def job(name, status="completed", conclusion=None, attempt=1):
    return {"name": name, "status": status, "conclusion": conclusion, "run_attempt": attempt}


def run(identifier, status="completed", head=HEAD, attempt=1, merge=MERGE, path=".github/workflows/ci.yaml"):
    workflows = [] if merge is None else [{"path": f"{REPOSITORY}/{path}@{merge}", "sha": merge,
                                           "ref": "refs/pull/42/merge"}]
    return {"id": identifier, "status": status, "head_sha": head, "run_attempt": attempt,
            "referenced_workflows": workflows,
            "html_url": f"https://github.com/{REPOSITORY}/actions/runs/{identifier}"}


def tests(conclusion, status="completed", attempt=1, parts=range(1, PARTS + 1)):
    """The test jobs of the given parts of a Full CI run in PARTS parts."""
    return [job(f"{CALLER} (part {part} of {PARTS}) / ci", status, conclusion, attempt) for part in parts]


def finder(status="completed", conclusion="success", attempt=1):
    return job(FINDER, status, conclusion, attempt)


SKIPPED_RUN = [finder(), job(CALLER, conclusion="skipped")]


class FakeGitHub:
    def __init__(self, runs, jobs, fail=None, label=None):
        self.runs = runs
        self.jobs = jobs
        self.fail = fail
        self.label = label
        self.calls = []

    def __call__(self, method, path):
        self.calls.append((method, path))
        parsed = urllib.parse.urlsplit(path)
        query = urllib.parse.parse_qs(parsed.query)
        if method == "DELETE":
            if self.label:
                raise self.label
            return None
        if self.fail:
            raise self.fail
        page, size = int(query["page"][0]), int(query["per_page"][0])
        if parsed.path.endswith(f"/actions/workflows/{earlier.WORKFLOW}/runs"):
            self.assertQuery(query)
            rows = [row for row in self.runs if row["head_sha"] == query["head_sha"][0]]
            return {"total_count": len(rows), "workflow_runs": rows[(page - 1) * size:page * size]}
        identifier = int(parsed.path.split("/")[-2])
        rows = self.jobs.get(identifier, [])
        if query.get("filter", ["latest"]) == ["latest"]:
            newest = max((row["run_attempt"] for row in rows), default=1)
            rows = [row for row in rows if row["run_attempt"] == newest]
        return {"total_count": len(rows), "jobs": rows[(page - 1) * size:page * size]}

    def assertQuery(self, query):
        if query["event"] != ["pull_request"]:
            raise AssertionError(query)


class CoversTest(unittest.TestCase):
    def test_a_completed_run_with_a_verdict_covers_the_head(self):
        for conclusion in ("success", "failure", "timed_out"):
            with self.subTest(conclusion=conclusion):
                self.assertTrue(earlier.covers(run(1), [finder(), *tests(conclusion)]))

    def test_a_completed_run_without_a_verdict_does_not_cover_the_head(self):
        for jobs in ([finder(), *tests("cancelled")], SKIPPED_RUN, [], [finder(conclusion="failure")]):
            with self.subTest(jobs=jobs):
                self.assertFalse(earlier.covers(run(1), jobs))

    def test_a_verdict_from_an_earlier_attempt_covers_the_head(self):
        self.assertTrue(earlier.covers(run(1), [finder(), *tests("success"), *tests("cancelled", attempt=2)]))

    def test_a_live_run_that_will_test_the_head_covers_it(self):
        helpers = [job(PREPARE, conclusion="skipped"), job(f"{CALLER} (part 1 of {PARTS}) / package-part", conclusion="skipped")]
        live = [
            (1, [finder("in_progress", None)]),
            (1, [finder("queued", None)]),
            (1, [finder()]),
            (1, [finder(conclusion="failure")]),
            (1, [finder(), *helpers]),
            (1, [finder(), job(PREPARE, "in_progress")]),
            (1, [finder(), *helpers, *tests(None, "queued")]),
            (2, [finder(), *tests("cancelled"), *tests(None, "queued", attempt=2)]),
            (2, [finder(), *helpers, *tests("cancelled"), finder("queued", None, attempt=2)]),
        ]
        for attempt, jobs in live:
            with self.subTest(attempt=attempt, jobs=jobs):
                self.assertTrue(earlier.covers(run(1, "in_progress", attempt=attempt), jobs))

    def test_a_live_run_with_nothing_left_to_test_does_not_cover_the_head(self):
        helpers = [job(PREPARE, conclusion="skipped"), job(f"{CALLER} (part 1 of {PARTS}) / package-part", conclusion="skipped")]
        for attempt, jobs in [(1, []), (1, SKIPPED_RUN), (1, [finder(), *helpers, *tests("cancelled")]),
                              (1, [finder(conclusion="cancelled")]), (1, [finder(conclusion="skipped")]),
                              (2, [finder(), finder(conclusion="cancelled", attempt=2)])]:
            with self.subTest(attempt=attempt, jobs=jobs):
                self.assertFalse(earlier.covers(run(1, "in_progress", attempt=attempt), jobs))

    def test_every_part_needs_a_verdict(self):
        mixed = [*tests("success", parts=[1]), *tests("failure", parts=[2]), *tests("timed_out", parts=[3])]
        self.assertTrue(earlier.covers(run(1), [finder(), *mixed]))
        later = [*tests("success", parts=[1, 2]), *tests("cancelled", parts=[3]), *tests("success", attempt=2, parts=[3])]
        self.assertTrue(earlier.covers(run(1, attempt=2), [finder(), *later]))
        missing = [[finder(), *tests("success", parts=[1, 2])],
                   [finder(), *tests("success", parts=[1, 2]), *tests("success", attempt=2, parts=[1])],
                   [finder(), *tests("success", parts=[1, 2]), job(f"{CALLER} (part 4 of {PARTS}) / ci", conclusion="success")],
                   [finder(), *tests("success", parts=[1, 2]), job(f"{CALLER} (part 3 of 4) / ci", conclusion="success")]]
        for jobs in missing:
            with self.subTest(jobs=jobs):
                self.assertFalse(earlier.covers(run(1, attempt=2), jobs))
        for conclusion in ("cancelled", "skipped"):
            for status in ("completed", "in_progress"):
                with self.subTest(conclusion=conclusion, status=status):
                    ended = [finder(), *tests("success", parts=[1, 2]), *tests(conclusion, parts=[3])]
                    self.assertFalse(earlier.covers(run(1, status), ended))

    def test_a_live_run_covers_the_head_while_each_part_without_a_verdict_still_runs(self):
        running = [*tests("success", parts=[1]), *tests(None, "in_progress", parts=[2]), *tests(None, "queued", parts=[3])]
        self.assertTrue(earlier.covers(run(1, "in_progress"), [finder(), *running]))
        again = [*tests("success", parts=[1, 2]), *tests("cancelled", parts=[3]), finder(attempt=2),
                 *tests(None, "queued", attempt=2, parts=[3])]
        self.assertTrue(earlier.covers(run(1, "in_progress", attempt=2), [finder(), *again]))
        for starting in ([*tests(None, "in_progress", parts=[1])], [*tests("success", parts=[1, 2])]):
            with self.subTest(starting=starting):
                self.assertTrue(earlier.covers(run(1, "in_progress"), [finder(), *starting]))
        ended = [*tests("success", parts=[1]), *tests(None, "in_progress", parts=[2]), *tests("cancelled", parts=[3])]
        self.assertFalse(earlier.covers(run(1, "in_progress"), [finder(), *ended]))

    def test_a_skipped_caller_covers_nothing_whatever_name_github_shows_for_it(self):
        for name in (CALLER, CALLER + " (part ${{ matrix.part }} of ${{ strategy.job-total }})", CALLER + " (part  of )"):
            for status in ("completed", "in_progress"):
                with self.subTest(name=name, status=status):
                    self.assertFalse(earlier.covers(run(1, status), [finder(), job(name, conclusion="skipped")]))


class EarlierRunTest(unittest.TestCase):
    def test_only_earlier_runs_of_the_same_head_count(self):
        github = FakeGitHub(
            [run(5), run(9), run(3, head=OTHER)],
            {5: SKIPPED_RUN, 9: [*tests("success")], 3: [*tests("success")]},
        )
        self.assertIsNone(earlier.earlier_run(github, REPOSITORY, HEAD, MERGE, 9))
        self.assertEqual(9, earlier.earlier_run(github, REPOSITORY, HEAD, MERGE, 10)["id"])

    def test_only_earlier_runs_of_the_same_merge_count(self):
        github = FakeGitHub(
            [run(4), run(5, merge=OTHER_MERGE), run(6, merge=None), run(7, path=".github/workflows/other.yaml")],
            {identifier: [*tests("success")] for identifier in (4, 5, 6, 7)},
        )
        self.assertEqual(4, earlier.earlier_run(github, REPOSITORY, HEAD, MERGE, 8)["id"])
        self.assertIsNone(earlier.earlier_run(github, REPOSITORY, HEAD, "e" * 40, 8))
        read = {path for method, path in github.calls if "/jobs" in path}
        self.assertEqual({f"/repos/{REPOSITORY}/actions/runs/4/jobs?filter=all&per_page=100&page=1"}, read)

    def test_a_cancelled_run_does_not_hide_an_older_verdict(self):
        github = FakeGitHub([run(4), run(7)], {4: [*tests("failure")], 7: [*tests("cancelled")]})
        self.assertEqual(4, earlier.earlier_run(github, REPOSITORY, HEAD, MERGE, 8)["id"])

    def test_a_cancelled_rerun_does_not_hide_an_earlier_attempts_verdict(self):
        attempts = [finder(), *tests("success"), finder(attempt=2), *tests("cancelled", attempt=2)]
        github = FakeGitHub([run(4)], {4: attempts})
        self.assertEqual(4, earlier.earlier_run(github, REPOSITORY, HEAD, MERGE, 8)["id"])

    def test_every_page_of_runs_is_read(self):
        runs = [run(identifier) for identifier in range(1, 151)]
        github = FakeGitHub(runs, {1: [*tests("success")]})
        self.assertEqual(1, earlier.earlier_run(github, REPOSITORY, HEAD, MERGE, 200)["id"])
        pages = [path for method, path in github.calls if "/workflows/" in path]
        self.assertEqual(2, len(pages))


class ClientTest(unittest.TestCase):
    def test_each_request_stops_at_the_overall_deadline(self):
        now, timeouts = [1000.0], []

        def urlopen(request, timeout):
            timeouts.append(timeout)
            return io.BytesIO(b'{"ok": true}')

        call = earlier.client({"GH_TOKEN": "token"}, budget=120, clock=lambda: now[0])
        with mock.patch.object(earlier.urllib.request, "urlopen", urlopen):
            now[0] += 10
            self.assertEqual({"ok": True}, call("GET", "/a"))
            now[0] += 100
            call("GET", "/b")
            now[0] += 10
            with self.assertRaises(TimeoutError):
                call("GET", "/c")
        self.assertEqual([30, 10], timeouts)

    def test_an_answer_that_keeps_arriving_stops_at_the_deadline(self):
        body = b'{"ok": true}'.ljust(100)

        class Dribble(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                self.send_response(200)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                for index in range(len(body)):
                    try:
                        self.wfile.write(body[index:index + 1])
                        self.wfile.flush()
                    except OSError:
                        return
                    time.sleep(0.05)

            def log_message(self, *args):
                pass

        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Dribble)
        self.addCleanup(server.server_close)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        self.addCleanup(server.shutdown)
        call = earlier.client({"GH_TOKEN": "token", "GITHUB_API_URL": f"http://127.0.0.1:{server.server_port}"},
                              budget=0.5)
        started = time.monotonic()
        with self.assertRaises(TimeoutError):
            call("GET", "/jobs")
        self.assertLess(time.monotonic() - started, 1.5)


class MainTest(unittest.TestCase):
    def setUp(self):
        self.directory = self.enterContext(tempfile.TemporaryDirectory())
        self.output = Path(self.directory, "output")
        self.env = {"GITHUB_REPOSITORY": REPOSITORY, "HEAD_SHA": HEAD, "GITHUB_SHA": MERGE, "GITHUB_RUN_ID": "10",
                    "PR_NUMBER": "42", "GITHUB_OUTPUT": str(self.output)}

    def main(self, github):
        printed = io.StringIO()
        with redirect_stdout(printed):
            self.assertEqual(0, earlier.main(self.env, github))
        return self.output.read_text(), printed.getvalue()

    def test_a_covered_head_starts_no_tests_and_names_the_run(self):
        output, printed = self.main(FakeGitHub([run(6)], {6: [*tests("success")]}))
        self.assertEqual("run=false\n", output)
        self.assertIn(f"https://github.com/{REPOSITORY}/actions/runs/6", printed)

    def test_a_head_without_a_covering_run_is_tested(self):
        output, printed = self.main(FakeGitHub([run(6)], {6: [*tests("cancelled")]}))
        self.assertEqual("run=true\n", output)
        self.assertNotIn("::warning::", printed)

    def test_a_verdict_on_another_base_does_not_stop_the_tests(self):
        output, printed = self.main(FakeGitHub([run(6, merge=OTHER_MERGE)], {6: [*tests("success")]}))
        self.assertEqual("run=true\n", output)
        self.assertNotIn("::warning::", printed)

    def test_a_run_that_does_not_know_its_merge_tests_the_head(self):
        del self.env["GITHUB_SHA"]
        output, printed = self.main(FakeGitHub([run(6)], {6: [*tests("success")]}))
        self.assertEqual("run=true\n", output)
        self.assertIn("::warning::Could not read the earlier Full CI runs", printed)

    def test_a_failed_read_tests_the_head(self):
        for error in (urllib.error.HTTPError("https://api.github.com", 502, "Bad Gateway", {}, None),
                      urllib.error.URLError("timed out"), TimeoutError("GitHub did not answer within 120 s")):
            with self.subTest(error=error):
                self.output.unlink(missing_ok=True)
                output, printed = self.main(FakeGitHub([run(6)], {6: [*tests("success")]}, fail=error))
                self.assertEqual("run=true\n", output)
                self.assertIn("::warning::Could not read the earlier Full CI runs", printed)

    def test_the_label_is_removed_so_the_next_add_starts_a_run(self):
        github = FakeGitHub([], {})
        self.main(github)
        self.assertIn(("DELETE", f"/repos/{REPOSITORY}/issues/42/labels/{earlier.LABEL}"), github.calls)

    def test_a_missing_label_is_not_reported(self):
        missing = urllib.error.HTTPError("https://api.github.com", 404, "Not Found", {}, None)
        output, printed = self.main(FakeGitHub([], {}, label=missing))
        self.assertEqual("run=true\n", output)
        self.assertNotIn("::warning::", printed)

    def test_a_refused_label_removal_still_decides(self):
        refused = urllib.error.HTTPError("https://api.github.com", 403, "Forbidden", {}, None)
        output, printed = self.main(FakeGitHub([run(6)], {6: [*tests("success")]}, label=refused))
        self.assertEqual("run=false\n", output)
        self.assertIn(f"::warning::Could not remove the {earlier.LABEL} label", printed)


if __name__ == "__main__":
    unittest.main()

"""proc_sampler.py's owner choice (owners_of) over a made-up process table, and one live run.

The table, not the machine: under `bazel test` every process of the test, the sampler among them,
descends from a process whose environment carries the test's own TEST_TARGET, so a live process of
no test cannot be made (job 154504315489 of run 50108669604 failed on one that tried).
"""
import json
import os
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path

SAMPLER = Path(__file__).with_name("proc_sampler.py")
sys.path.insert(0, str(SAMPLER.parent))
import proc_sampler  # noqa: E402

BURN = 'end=$(($(date +%s) + 4)); while [ "$(date +%s)" -lt "$end" ]; do :; done'


def process(pid, ppid, comm, start):
    return {"comm": comm, "ppid": ppid, "ticks": 0, "start": start, "rss": 0}


class OwnerChoice(unittest.TestCase):
    """init, a leg's bash and the sampler under it; a test's own process and the two children it
    started, the second of which dropped TEST_TARGET; and a process of no test with a child."""

    TABLE = {
        1: process(1, 0, "systemd", 10),
        100: process(100, 1, "bash", 20),
        101: process(101, 100, "python3", 30),
        200: process(200, 100, "api_test", 40),
        201: process(201, 200, "postgres", 50),
        202: process(202, 200, "sh", 60),
        300: process(300, 100, "sh", 70),
        301: process(301, 300, "shellcheck", 80),
    }
    TARGETS = {1: "", 100: "", 101: "", 200: "//packages:api_test", 201: "//packages:api_test", 202: "", 300: "", 301: ""}

    def owners(self, table=None, targets=None, known=None):
        table = self.TABLE if table is None else table
        return {pid: proc_sampler.owners_of(table, self.TARGETS if targets is None else targets, known or {})[(pid, stat["start"])]
                for pid, stat in table.items()}

    def test_a_process_counts_to_its_own_test(self):
        self.assertEqual(self.owners()[200], "//packages:api_test")

    def test_a_child_that_kept_the_variable_counts_to_that_test(self):
        self.assertEqual(self.owners()[201], "//packages:api_test")

    def test_a_child_that_dropped_the_variable_counts_to_its_nearest_test(self):
        self.assertEqual(self.owners()[202], "//packages:api_test")

    def test_a_process_of_no_test_counts_to_its_name(self):
        self.assertEqual(self.owners()[300], "sh")
        self.assertEqual(self.owners()[1], "systemd")
        self.assertEqual(self.owners()[101], "python3")

    def test_a_child_of_no_test_counts_to_its_own_name_not_its_parents(self):
        self.assertEqual(self.owners()[301], "shellcheck")

    def test_a_test_started_before_its_parent_still_takes_the_parents_test(self):
        # /proc gives no order, and the table is read by start time, so a child whose pid is lower
        # than its parent's still reads after it.
        table = {5: process(5, 9, "sh", 90), 9: process(9, 1, "api_test", 85), 1: process(1, 0, "systemd", 10)}
        self.assertEqual(self.owners(table, {5: "", 9: "//packages:api_test", 1: ""})[5], "//packages:api_test")

    def test_an_unreadable_environment_counts_the_process_to_its_nearest_test(self):
        # test_target returns None where /proc/<pid>/environ cannot be read, as for a process of
        # another user; a child of a test still counts to it.
        self.assertEqual(self.owners(targets={**self.TARGETS, 202: None})[202], "//packages:api_test")
        self.assertEqual(self.owners(targets={**self.TARGETS, 300: None})[300], "sh")

    def test_a_process_keeps_the_owner_it_was_first_given(self):
        known = {(202, 60): "//packages:other_test"}
        self.assertEqual(self.owners(known=known)[202], "//packages:other_test")

    def test_a_reused_pid_takes_a_new_owner(self):
        # The earlier owner is keyed by the pid and the start time, so the process that followed it
        # at that pid is read anew.
        known = {(300, 15): "//packages:gone_test"}
        self.assertEqual(self.owners(known=known)[300], "sh")


class LiveRun(unittest.TestCase):
    def test_the_sampler_counts_a_tests_child_and_writes_whole_lines(self):
        with tempfile.TemporaryDirectory() as scratch:
            out = Path(scratch) / "samples.jsonl"
            sampler = subprocess.Popen([sys.executable, str(SAMPLER), str(out), "0.5"])
            try:
                time.sleep(1)
                bare = {name: value for name, value in os.environ.items() if name != "TEST_TARGET"}
                # The test's own process sleeps; only its child, which drops TEST_TARGET, burns.
                burner = subprocess.Popen(["sh", "-c", f"env -u TEST_TARGET sh -c '{BURN}' & sleep 5"],
                                          env={**bare, "TEST_TARGET": "//fake:burn_test"})
                burner.wait(timeout=30)
                time.sleep(1)
            finally:
                sampler.send_signal(signal.SIGTERM)
                sampler.wait(timeout=30)
            records = [json.loads(line) for line in out.read_text().splitlines()]
        self.assertTrue(records, "the sampler wrote no line")
        burned = [record["groups"]["//fake:burn_test"][0] for record in records if "//fake:burn_test" in record["groups"]]
        self.assertTrue(burned and max(burned) >= 0.05, f"no CPU of the test's child counted to the test: {burned}")
        self.assertTrue(all(len(record["groups"]["//fake:burn_test"]) == 3
                            for record in records if "//fake:burn_test" in record["groups"]))
        self.assertTrue(all({"t", "cpu", "avail_mb", "swap_free_mb", "groups"} <= set(record) for record in records))


if __name__ == "__main__":
    unittest.main()

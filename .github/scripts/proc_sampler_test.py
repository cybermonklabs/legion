"""proc_sampler.py's attribution: a test's child that keeps no TEST_TARGET counts to the test, a
process of no test counts to its name, and SIGTERM ends the file on a whole line."""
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
BURN = "end=$(($(date +%s) + 4)); while [ \"$(date +%s)\" -lt \"$end\" ]; do :; done"


class Attribution(unittest.TestCase):
    def test_a_tests_child_counts_to_the_test_and_any_other_process_to_its_name(self):
        with tempfile.TemporaryDirectory() as scratch:
            out = Path(scratch) / "samples.jsonl"
            sampler = subprocess.Popen([sys.executable, str(SAMPLER), str(out), "0.5"])
            try:
                time.sleep(1)
                bare = {name: value for name, value in os.environ.items() if name != "TEST_TARGET"}
                # The test's own process sleeps; only its child, which drops TEST_TARGET, burns.
                test = subprocess.Popen(
                    ["sh", "-c", f"env -u TEST_TARGET sh -c '{BURN}' & sleep 5"],
                    env={**bare, "TEST_TARGET": "//fake:burn_test"})
                other = subprocess.Popen(["sh", "-c", BURN], env=bare)
                test.wait(timeout=30)
                other.wait(timeout=30)
                time.sleep(1)
            finally:
                sampler.send_signal(signal.SIGTERM)
                sampler.wait(timeout=30)
            lines = out.read_text().splitlines()
        self.assertTrue(lines, "the sampler wrote no line")
        records = [json.loads(line) for line in lines]
        burned = [record["groups"]["//fake:burn_test"][0] for record in records if "//fake:burn_test" in record["groups"]]
        self.assertTrue(burned and max(burned) >= 0.05, f"no CPU of the test's child counted to the test: {burned}")
        self.assertTrue(all(len(record["groups"]["//fake:burn_test"]) == 3
                            for record in records if "//fake:burn_test" in record["groups"]))
        self.assertTrue(any(record["groups"].get("sh", [0])[0] >= 0.05 for record in records),
                        "the process of no test did not count to its name")
        self.assertTrue(all({"t", "cpu", "avail_mb", "swap_free_mb", "groups"} <= set(record) for record in records))


if __name__ == "__main__":
    unittest.main()

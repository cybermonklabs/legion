"""Tests for .github/scripts/ci-disk-floor.py, with real processes and a stand-in disk."""

import contextlib
import importlib.util
import os
import select
import signal
import subprocess
import tempfile
import time
import unittest
from pathlib import Path

SCRIPT = Path(__file__).with_name("ci-disk-floor.py")
spec = importlib.util.spec_from_file_location("ci_disk_floor", SCRIPT)
floor = importlib.util.module_from_spec(spec)
spec.loader.exec_module(floor)

GIB = 1 << 30
ROOMY = (100 * GIB, 9_000_000, 10_000_000)
FULL = (3 * GIB, 9_000_000, 10_000_000)


def disk(*readings):
    """Return each reading once, then the last one again."""
    readings = list(readings)
    return lambda path: readings.pop(0) if len(readings) > 1 else readings[0]


def alive(pid):
    """Return whether PID still runs. One that ended does not, whether it is a zombie or is reaped during the read."""
    try:
        stat = Path(f"/proc/{pid}/stat").read_text()
    except (FileNotFoundError, ProcessLookupError):
        return False
    return not stat.rpartition(") ")[2].startswith(("Z", "X"))


def stop(process):
    with contextlib.suppress(ProcessLookupError):
        os.killpg(process.pid, signal.SIGKILL)
    process.wait()


def wait_for(path):
    for _ in range(100):
        if path.exists():
            return
        time.sleep(0.05)
    raise AssertionError(f"{path.name} did not appear in 5 s")


def full_pipe(test):
    """Return the write end of a pipe that is full and that no one reads until the test ends."""
    reader, writer = os.pipe()
    test.addCleanup(os.close, writer)
    test.addCleanup(os.close, reader)
    os.set_blocking(writer, False)
    with contextlib.suppress(BlockingIOError):
        while True:
            os.write(writer, b"x" * 4096)
    os.set_blocking(writer, True)
    return writer


class DiskFloorTest(unittest.TestCase):
    def start(self, script):
        process = subprocess.Popen(["bash", "-c", script], start_new_session=True,
                                   cwd=self.enterContext(tempfile.TemporaryDirectory()))
        self.addCleanup(stop, process)
        return process

    def watch(self, process, measure, **given):
        with tempfile.TemporaryFile() as log:
            result = floor.watch(process.pid, "test", measure=measure, period=0.05, log=log.fileno(), **given)
            log.seek(0)
            return result, log.read().decode()

    def test_the_floor_counts_bytes_and_inodes_and_zero_turns_a_floor_off(self):
        for space, bytes_floor, inodes_percent, want in (
            ((4 * GIB, 500, 1000), 4 * GIB, 1, False),
            ((4 * GIB - 1, 500, 1000), 4 * GIB, 1, True),
            ((100 * GIB, 10, 1000), 4 * GIB, 1, False),
            ((100 * GIB, 9, 1000), 4 * GIB, 1, True),
            ((0, 0, 1000), 0, 0, False),
            ((100 * GIB, 0, 0), 4 * GIB, 1, False),
        ):
            with self.subTest(space=space, bytes_floor=bytes_floor, inodes_percent=inodes_percent):
                self.assertIs(floor.below(space, bytes_floor, inodes_percent), want)

    def test_a_command_that_ends_above_the_floor_is_left_alone(self):
        process = self.start("sleep 0.3")
        result, out = self.watch(process, disk(ROOMY))
        self.assertEqual(result, "exited")
        self.assertEqual(out, "")
        self.assertEqual(process.wait(), 0)

    def test_a_disk_under_the_floor_stops_the_command_with_sigterm_and_an_error(self):
        process = self.start("exec sleep 30")
        started = time.monotonic()
        result, out = self.watch(process, disk(ROOMY, ROOMY, FULL))
        self.assertEqual(result, "stopped")
        self.assertEqual(process.wait(), -signal.SIGTERM)
        self.assertLess(time.monotonic() - started, 10)
        self.assertEqual(out.count("\n"), 1, out)
        self.assertTrue(out.startswith("::error title=Runner disk below its floor::Bazel test was stopped because / had "
                                       "3.0 GiB and 9,000,000 of 10,000,000 inodes free, under the floor of 4.0 GiB "
                                       "or 1%25 of inodes."), out)

    def test_too_few_inodes_stop_the_command(self):
        process = self.start("exec sleep 30")
        result, out = self.watch(process, disk((100 * GIB, 99_999, 10_000_000)))
        self.assertEqual(result, "stopped")
        self.assertIn("99,999 of 10,000,000 inodes free", out)

    def test_a_command_that_ignores_sigterm_is_killed_with_its_children(self):
        record = Path(self.enterContext(tempfile.TemporaryDirectory())) / "child"
        process = self.start(f"trap '' TERM; sleep 30 & echo $! > {record}; wait")
        for _ in range(100):
            if record.exists() and record.read_text().strip():
                break
            time.sleep(0.05)
        child = int(record.read_text())
        result, out = self.watch(process, disk(FULL), grace=0.3)
        self.assertEqual(result, "killed")
        self.assertEqual(process.wait(), -signal.SIGKILL)
        for _ in range(100):
            if not alive(child):
                break
            time.sleep(0.05)
        self.assertFalse(alive(child), "the child of the stopped command is still running")
        self.assertIn("still ran 0.3 s after SIGTERM, so it and its children were killed", out)

    def test_a_parent_that_ignores_sigterm_stops_when_its_child_takes_it_like_bazelisk(self):
        ready = Path(self.enterContext(tempfile.TemporaryDirectory())) / "ready"
        process = self.start(f"sleep 30 & trap '' TERM; : > {ready}; wait $!")
        wait_for(ready)
        started = time.monotonic()
        result, out = self.watch(process, disk(ROOMY, FULL), grace=10)
        self.assertEqual(result, "stopped", out)
        self.assertEqual(process.wait(), 128 + signal.SIGTERM)
        self.assertLess(time.monotonic() - started, 5)

    def test_the_watcher_started_by_the_shell_that_becomes_the_command_spares_itself(self):
        ready = Path(self.enterContext(tempfile.TemporaryDirectory())) / "ready"
        shell = (f"(for _ in $(seq 100); do [ -e {ready} ] && break; sleep 0.05; done; "
                 f"exec python3 -I {SCRIPT} $$ test) & "
                 f"exec bash -c 'sleep 30 & trap \"\" TERM; : > {ready}; wait $!'")
        environment = dict(os.environ, CI_DISK_FLOOR_BYTES=str(1 << 62))
        started = time.monotonic()
        ran = subprocess.run(["bash", "-c", shell], env=environment, capture_output=True, text=True, timeout=30,
                             cwd=self.enterContext(tempfile.TemporaryDirectory()))
        self.assertEqual(ran.returncode, 128 + signal.SIGTERM, ran.stderr)
        self.assertLess(time.monotonic() - started, 5)
        self.assertIn("::error title=Runner disk below its floor::Bazel test was stopped", ran.stdout)

    def test_a_process_name_that_is_not_utf8_does_not_break_the_walk(self):
        directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        name = os.fsencode(directory) + b"/\xffsleep"
        os.symlink("/bin/sleep", name)
        child = subprocess.Popen([name, "30"])
        self.addCleanup(child.wait)
        self.addCleanup(child.kill)
        for _ in range(100):
            if b"\xff" in Path(f"/proc/{child.pid}/stat").read_bytes():
                break
            time.sleep(0.05)
        self.assertIn(child.pid, [process for process, _ in floor.walk(os.getpid())])

    def test_both_floors_off_leave_the_command_alone(self):
        process = self.start("exec sleep 30")
        result, out = self.watch(process, disk(FULL), floor_bytes=0, floor_inodes_percent=0)
        self.assertEqual((result, out), ("off", ""))
        self.assertTrue(alive(process.pid))

    def test_a_broken_log_still_stops_the_command(self):
        reader, writer = os.pipe()
        os.close(reader)
        self.addCleanup(os.close, writer)
        process = self.start("exec sleep 30")
        result = floor.watch(process.pid, "test", measure=disk(FULL), period=0.05, log=writer)
        self.assertEqual(result, "stopped")
        self.assertEqual(process.wait(), -signal.SIGTERM)

    def test_a_log_that_no_one_reads_does_not_hold_up_the_kill(self):
        log = full_pipe(self)
        ready = Path(self.enterContext(tempfile.TemporaryDirectory())) / "ready"
        process = self.start(f"trap '' TERM; : > {ready}; exec sleep 30")
        wait_for(ready)
        started = time.monotonic()
        result = floor.watch(process.pid, "test", measure=disk(FULL), period=0.05, grace=0.3, report_wait=0.2, log=log)
        self.assertEqual(result, "killed")
        self.assertLess(time.monotonic() - started, 3)
        self.assertEqual(process.wait(), -signal.SIGKILL)

    def test_a_child_that_outlives_its_stopped_parent_is_killed(self):
        directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        record, ready, child_ready = directory / "child", directory / "ready", directory / "child-ready"
        process = self.start(f"(trap '' TERM; : > {child_ready}; exec sleep 30) & echo $! > {record}; "
                             f"trap 'exit 8' TERM; : > {ready}; wait")
        wait_for(ready)
        wait_for(child_ready)
        child = int(record.read_text())
        result, out = self.watch(process, disk(FULL), grace=0.3)
        self.assertEqual(result, "killed", out)
        self.assertEqual(process.wait(), 8)
        for _ in range(100):
            if not alive(child):
                break
            time.sleep(0.05)
        self.assertFalse(alive(child), "the child of the stopped command is still running")

    def test_a_command_that_is_already_gone_is_not_watched(self):
        process = self.start("exit 0")
        process.wait()
        result, out = self.watch(process, disk(FULL))
        self.assertEqual(result, "gone")
        self.assertEqual(out, "")

    def test_the_command_line_reads_the_floors_and_path_from_the_environment(self):
        volume = self.enterContext(tempfile.TemporaryDirectory())
        environment = dict(os.environ, CI_DISK_FLOOR_BYTES=str(1 << 62), CI_DISK_FLOOR_INODES_PERCENT="0",
                           CI_DISK_FLOOR_PATH=volume)
        ran = subprocess.run(["bash", "-c", f"python3 -I {SCRIPT} $$ build & exec sleep 30"], env=environment,
                             capture_output=True, text=True, timeout=20)
        self.assertEqual(ran.returncode, -signal.SIGTERM, ran.stderr)
        reported, = (line for line in ran.stdout.splitlines() if line.startswith("::error "))
        self.assertIn(volume, reported)
        off = dict(os.environ, CI_DISK_FLOOR_BYTES="0", CI_DISK_FLOOR_INODES_PERCENT="0")
        ran = subprocess.run(["bash", "-c", f"python3 -I {SCRIPT} $$ build & exec sleep 0.5"], env=off,
                             capture_output=True, text=True, timeout=20)
        self.assertEqual((ran.returncode, ran.stdout, ran.stderr), (0, "", ""))

    def test_the_command_line_leaves_a_process_that_is_not_its_parent_alone(self):
        process = self.start("exec sleep 30")
        environment = dict(os.environ, CI_DISK_FLOOR_BYTES=str(1 << 62))
        ran = subprocess.run(["python3", "-I", str(SCRIPT), str(process.pid), "build"], env=environment,
                             capture_output=True, text=True, timeout=20)
        self.assertEqual((ran.returncode, ran.stdout), (0, ""), ran.stderr)
        self.assertTrue(alive(process.pid))

    def test_the_command_line_ends_after_the_command_while_no_one_reads_its_log(self):
        for errors_to in ("the same full pipe", "a file"):
            with self.subTest(errors_to=errors_to):
                log = full_pipe(self)
                directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
                errors = self.enterContext(tempfile.TemporaryFile())
                record = directory / "watcher"
                environment = dict(os.environ, CI_DISK_FLOOR_BYTES=str(1 << 62))
                leader = subprocess.Popen(
                    ["bash", "-c", f"python3 -I {SCRIPT} $$ test & echo $! > {record}; exec sleep 30"],
                    env=environment, stdout=log, stderr=log if errors_to == "the same full pipe" else errors,
                    cwd=directory, start_new_session=True)
                self.addCleanup(stop, leader)
                self.assertEqual(leader.wait(timeout=20), -signal.SIGTERM)
                try:
                    watcher = os.pidfd_open(int(record.read_text()))
                except ProcessLookupError:
                    continue
                self.addCleanup(os.close, watcher)
                ended = select.poll()
                ended.register(watcher, select.POLLIN)
                self.assertTrue(ended.poll((floor.REPORT_WAIT + 5) * 1000),
                                f"the watcher still ran {floor.REPORT_WAIT + 5} s after the command ended")
                errors.seek(0)
                self.assertEqual(errors.read(), b"")

    def test_the_command_line_refuses_other_arguments(self):
        for arguments in ([], ["1"], ["x", "test"], ["1", "test", "extra"]):
            with self.subTest(arguments=arguments):
                ran = subprocess.run(["python3", "-I", str(SCRIPT), *arguments], capture_output=True, text=True, timeout=20)
                self.assertEqual(ran.returncode, 1)
                self.assertIn("usage: ci-disk-floor.py PID COMMAND", ran.stderr)


if __name__ == "__main__":
    unittest.main()

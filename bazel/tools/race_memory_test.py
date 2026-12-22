"""The branches of race_memory.py that race-memory-cap.test.sh cannot reach from outside it.

That harness runs the sampler under with-tools.sh around real commands: a peak over the cap, one
in a process below the test, a peak under the cap, a test's own status, a bad cap and a TERM. Two
of its fail-closed rules need a walk of the process tree that cannot read the tree, which no real
command gives, so these cases call run() in this process with the walk replaced, and the walk
where the kernel lists no children runs over a stand-in pgrep. A kernel reports `VmHWM` or does
not (gVisor), so which number decides, and the limit's edge, are run over walks that return
fixture `/proc/<pid>/status` texts, and the functions the sampling loop reads its numbers with
are called alone over such texts.
"""

import contextlib
import io
import os
import signal
import tempfile
import unittest
from unittest import mock

import race_memory


def run_sampler(argv: list[str], limit_kb: int) -> tuple[int, str]:
    """run() over argv in this process, sampling every 0.1 s: its status and what it wrote."""
    out = io.StringIO()
    with mock.patch.object(race_memory, "SAMPLE_SECONDS", 0.1), contextlib.redirect_stdout(out):
        status = race_memory.run(argv, limit_kb)
    return status, out.getvalue()


def status_text(name: str, rss: int | None, hwm: int | None, pid: int = 7) -> str:
    lines = [f"Name:\t{name}", f"Tgid:\t{pid}", f"Pid:\t{pid}"]
    if hwm is not None:
        lines.append(f"VmHWM:\t{hwm} kB")
    if rss is not None:
        lines.append(f"VmRSS:\t{rss} kB")
    return "\n".join(lines) + "\n"


class UnreadTreeTest(unittest.TestCase):
    def setUp(self) -> None:
        # run() installs a TERM handler of its own; leave this process's as it found it.
        previous = signal.getsignal(signal.SIGTERM)
        self.addCleanup(signal.signal, signal.SIGTERM, previous)

    def test_a_run_whose_process_no_walk_read_fails(self) -> None:
        with mock.patch.object(race_memory, "tree_statuses", return_value=[]):
            status, out = run_sampler(["sh", "-c", "sleep 0.3"], 8388608)
        self.assertEqual(status, 1, out)
        self.assertIn("no walk read the command's process, so the limit was not checked", out)

    def test_a_walk_that_missed_part_of_the_tree_fails_a_passing_run(self) -> None:
        def unread(pid: int) -> list[int]:
            raise race_memory.ChildrenUnread(f"pgrep -P {pid} exited 2")

        with (
            mock.patch.object(race_memory, "children_listed", return_value=False),
            mock.patch.object(race_memory, "pgrep_children", unread),
        ):
            status, out = run_sampler(["sh", "-c", "sleep 0.3"], 8388608)
        self.assertEqual(status, 1, out)
        self.assertIn("could not read the command's descendants", out)


class FixtureWalkTest(unittest.TestCase):
    """run() over walks that return fixture texts: which number decides, and the limit's edge."""

    def setUp(self) -> None:
        previous = signal.getsignal(signal.SIGTERM)
        self.addCleanup(signal.signal, signal.SIGTERM, previous)

    def run_over(
        self, statuses: list[str], limit_kb: int, later: list[str] | None = None
    ) -> tuple[int, str]:
        """run() whose first walk returns statuses, and each later walk later (statuses again
        when later is None)."""
        walks = iter([statuses])

        def walk(*_: object) -> list[str]:
            return next(walks, statuses if later is None else later)

        with mock.patch.object(race_memory, "tree_statuses", side_effect=walk):
            return run_sampler(["sh", "-c", "sleep 0.3"], limit_kb)

    def test_a_vmhwm_over_the_limit_fails_while_every_sampled_vmrss_is_under(self) -> None:
        status, out = self.run_over([status_text("docs.test", 100, 900)], 512)
        self.assertEqual(status, 1, out)
        self.assertIn("the peak was 900 kB (VmHWM), the limit 512 kB", out)
        self.assertIn("the peak of 900 kB passed the limit of 512 kB", out)

    def test_without_vmhwm_the_largest_sampled_vmrss_decides(self) -> None:
        status, out = self.run_over([status_text("docs.test", 600, None)], 512)
        self.assertEqual(status, 1, out)
        self.assertIn("the peak was 600 kB (VmRSS), the limit 512 kB", out)

    def test_a_peak_of_an_early_walk_stays_the_peak_when_later_walks_are_lower(self) -> None:
        for field, high, low in (
            ("VmHWM", status_text("docs.test", 100, 900), status_text("docs.test", 100, 100)),
            ("VmRSS", status_text("docs.test", 600, None), status_text("docs.test", 100, None)),
        ):
            with self.subTest(field=field):
                status, out = self.run_over([high], 512, later=[low])
                self.assertEqual(status, 1, out)
                peak = 900 if field == "VmHWM" else 600
                self.assertIn(f"the peak was {peak} kB ({field}), the limit 512 kB", out)

    def test_a_peak_at_the_limit_passes_and_one_kb_over_fails(self) -> None:
        at, out = self.run_over([status_text("docs.test", 100, 512)], 512)
        self.assertEqual(at, 0, out)
        over, out = self.run_over([status_text("docs.test", 100, 513)], 512)
        self.assertEqual(over, 1, out)


class KernelWalkTest(unittest.TestCase):
    """The kernel route of the walk: a process gone between the list and the read is skipped,
    and a file of a live process that cannot be read fails the walk."""

    def test_a_gone_process_is_skipped(self) -> None:
        for error in (FileNotFoundError, ProcessLookupError):
            with self.subTest(error=error.__name__):
                with mock.patch.object(race_memory.Path, "read_bytes", side_effect=error):
                    self.assertEqual(race_memory.tree_statuses(4242, lambda pid: []), [])
                with mock.patch.object(race_memory.Path, "iterdir", side_effect=error):
                    self.assertEqual(race_memory.kernel_children(4242), [])

    def test_a_status_that_cannot_be_read_fails_the_walk(self) -> None:
        denied = PermissionError(13, "denied")
        with mock.patch.object(race_memory.Path, "read_bytes", side_effect=denied):
            with self.assertRaisesRegex(race_memory.ChildrenUnread, "status could not be read"):
                race_memory.tree_statuses(4242, lambda pid: [])

    def test_a_list_of_children_that_cannot_be_read_fails_the_walk(self) -> None:
        with mock.patch.object(race_memory.Path, "iterdir", side_effect=OSError(5, "I/O error")):
            with self.assertRaisesRegex(race_memory.ChildrenUnread, "task could not be read"):
                race_memory.kernel_children(4242)
        tasks = [race_memory.Path("/proc/4242/task/4242")]
        with (
            mock.patch.object(race_memory.Path, "iterdir", return_value=tasks),
            mock.patch.object(race_memory.Path, "read_text", side_effect=PermissionError(13, "no")),
        ):
            with self.assertRaisesRegex(race_memory.ChildrenUnread, "children could not be read"):
                race_memory.kernel_children(4242)


class PgrepTest(unittest.TestCase):
    """pgrep_children, the walk where the kernel lists no children, over a stand-in pgrep first on
    PATH: its failure, its timeout and its absence each fail the walk rather than read as no
    children."""

    def pgrep(self, script: str | None, seconds: float = race_memory.PGREP_SECONDS) -> list[int]:
        """pgrep_children with a stand-in pgrep running script, or with no pgrep on PATH at all
        (script None), under a timeout of seconds."""
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        path = directory.name
        if script is not None:
            stand_in = os.path.join(directory.name, "pgrep")
            with open(stand_in, "w") as file:
                file.write("#!/bin/sh\n" + script)
            os.chmod(stand_in, 0o755)
            path += os.pathsep + os.environ.get("PATH", "")
        with (
            mock.patch.dict(os.environ, {"PATH": path}),
            mock.patch.object(race_memory, "PGREP_SECONDS", seconds),
        ):
            return race_memory.pgrep_children(4242)

    def test_the_children_pgrep_lists(self) -> None:
        self.assertEqual(self.pgrep("echo 11\necho 22\n"), [11, 22])

    def test_no_children_where_pgrep_finds_none(self) -> None:
        self.assertEqual(self.pgrep("exit 1\n"), [])

    def test_a_pgrep_that_fails_fails_the_walk(self) -> None:
        with self.assertRaisesRegex(race_memory.ChildrenUnread, "exited 2"):
            self.pgrep("echo 'pgrep: no /proc' >&2\nexit 2\n")

    def test_a_pgrep_that_does_not_end_fails_the_walk(self) -> None:
        with self.assertRaisesRegex(race_memory.ChildrenUnread, "did not end"):
            self.pgrep("exec sleep 5\n", seconds=0.2)

    def test_no_pgrep_to_run_fails_the_walk(self) -> None:
        with self.assertRaisesRegex(race_memory.ChildrenUnread, "could not run"):
            self.pgrep(None)


class ReadingTest(unittest.TestCase):
    def test_a_name_cannot_forge_a_field(self) -> None:
        # gVisor writes a name's newline unescaped, so a field can follow it before the real ones.
        text = "Name:\tevil\nVmHWM:\t99999999 kB\nTgid:\t7\nVmRSS:\t100 kB\n"
        self.assertIsNone(race_memory.status_kb(text, "VmHWM"))
        self.assertEqual(race_memory.status_kb(text, "VmRSS"), 100)

    def test_the_peak_is_vmhwm_where_the_kernel_reports_it_and_vmrss_where_it_does_not(self) -> None:
        self.assertEqual(race_memory.choose_peak(500, 300), (500, "VmHWM"))
        self.assertEqual(race_memory.choose_peak(None, 300), (300, "VmRSS"))

    def test_a_walk_takes_the_largest_process_not_the_sum(self) -> None:
        sample = race_memory.summarize(
            [status_text("go", 100, 900, 7), status_text("docs.test", 400, 600, 8)], 5.0, "TestA"
        )
        assert sample is not None
        self.assertEqual((sample.rss_kb, sample.hwm_kb, sample.comm), (400, 900, "docs.test"))

    def test_a_walk_of_exited_processes_is_no_sample(self) -> None:
        self.assertIsNone(race_memory.summarize([status_text("zombie", None, None)], 5.0, "none"))

    def test_only_a_vmhwm_peak_warns_of_another_moment(self) -> None:
        highest = race_memory.Sample(seconds=5.0, rss_kb=400, hwm_kb=None, comm="x", tests="TestA")
        hwm = race_memory.decision_line(900, "VmHWM", 512, highest)
        rss = race_memory.decision_line(400, "VmRSS", 256, highest)
        self.assertIn("another moment", hwm)
        self.assertNotIn("another moment", rss)
        self.assertIn("the peak of 400 kB passed the limit of 256 kB", rss)

    def test_a_line_names_tests_up_to_its_cap_and_counts_the_rest(self) -> None:
        tests = [f"Test{i:04d}" + "x" * 90 for i in range(40)]
        line = race_memory.named(tests)
        self.assertLessEqual(len(line.encode()), race_memory.NAMES_BYTES + 64)
        self.assertRegex(line, r", and \d+ more \(40 in all\)$")
        self.assertEqual(race_memory.named([]), "none")


if __name__ == "__main__":
    unittest.main()

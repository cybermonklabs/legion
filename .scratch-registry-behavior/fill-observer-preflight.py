#!/usr/bin/env python3
import contextlib
import copy
import importlib.util
import io
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import unittest
from unittest import mock


MODULE_PATH = Path(__file__).with_name("fill-observer.py")
MODULE_SPEC = importlib.util.spec_from_file_location("fill_observer", MODULE_PATH)
observer = importlib.util.module_from_spec(MODULE_SPEC)
MODULE_SPEC.loader.exec_module(observer)
HOST = "pid:[1]"
ACTION = "pid:[2]"
OBSERVER = (90, 90)
START = 100
COMMAND = [
    "bazel-out/host/bin/tools/moves/internal/gazellefill/gazellefill",
    "gazelle", "go", "module.gazelle_cache.disk-cache", "module.vendor",
    "module.go.mod", "module.go.sum",
]
SPEC = {
    "command_args": COMMAND,
    "target_label": "//fixture:registry_gazelle_cache",
    "mnemonic": "RegistryGazelleCache",
    "source": "synthetic-preflight-only",
    "reservation": {"cpu": 4, "memory_MB": 1478, "memory_bytes": 1478000000},
}
LIVE_PROCESS = "--live-process" in sys.argv


def process(pid, parent, namespace, own, waited=0, startticks=103,
            executable="worker", argv=None, state="S"):
    argv = list(argv) if argv is not None else [executable]
    return {
        "pid": pid, "startticks": startticks, "ppid": parent,
        "pid_namespace": namespace, "utime_ticks": own, "stime_ticks": 0,
        "cutime_ticks": waited, "cstime_ticks": 0,
        "comm": os.path.basename(argv[0])[:15], "state": state,
        "argv": argv, "argv0": argv[0],
        "outer_bazel": os.path.basename(argv[0]).startswith("bazel"),
        "rss_bytes": 1048576, "pss_bytes": 524288,
        "cwd": "/fixture/sandbox/execroot/workspace",
        "exe": "/fixture/" + argv[0],
    }


def fixture():
    return {
        10: process(10, 1, HOST, 500, startticks=80, executable="bazel"),
        20: process(20, 10, HOST, 1, startticks=101,
                    argv=["/tools/linux-sandbox", "--", *COMMAND]),
        21: process(21, 20, ACTION, 2, startticks=102, argv=COMMAND),
        22: process(22, 20, ACTION, 7, executable="bazel"),
        90: process(90, 1, HOST, 1, startticks=90, executable="python3"),
        99: process(99, 1, HOST, 400, executable="bazel"),
    }


def membership():
    return observer.Membership(HOST, OBSERVER, COMMAND, START)


def finish(scope, account, rows=None, errors=None):
    return account.summary(scope.seed_ids, scope.stop_snapshot(rows or {}, errors or []))


class MatcherTests(unittest.TestCase):
    def test_exact_arguments_and_executable_path_boundary(self):
        self.assertTrue(observer.is_fill_action(COMMAND, COMMAND))
        self.assertTrue(observer.is_fill_action(["/sandbox/execroot/" + COMMAND[0], *COMMAND[1:]], COMMAND))
        for index in range(7):
            wrong = list(COMMAND)
            wrong[index] += "-other"
            with self.subTest(index=index):
                self.assertFalse(observer.is_fill_action(wrong, COMMAND))
        self.assertFalse(observer.is_fill_action(COMMAND + ["extra"], COMMAND))
        self.assertFalse(observer.is_fill_action(COMMAND[:-1], COMMAND))
        self.assertFalse(observer.is_fill_action(["/unrelated/gazellefill", *COMMAND[1:]], COMMAND))
        self.assertFalse(observer.is_fill_action(["/unrelated/not" + COMMAND[0], *COMMAND[1:]], COMMAND))
        self.assertFalse(observer.is_fill_action([], COMMAND))

    def test_wrapper_containing_nested_argv_is_not_a_seed(self):
        for wrapper in ("linux-sandbox", "process-wrapper"):
            self.assertFalse(observer.is_fill_action([wrapper, "--", *COMMAND], COMMAND))
            self.assertFalse(observer.is_fill_action([wrapper, *COMMAND[1:]], COMMAND))
        self.assertFalse(observer.is_fill_action(["sh", "-c", " ".join(COMMAND)], COMMAND))

    def test_spec_requires_action_identity_and_unchanged_reservation(self):
        original = copy.deepcopy(SPEC)
        self.assertEqual(observer.validate_spec(SPEC), original)
        self.assertEqual(SPEC, original)
        for key, value in (("command_args", COMMAND[:-1]), ("mnemonic", "OtherAction"),
                           ("target_label", ""), ("source", None),
                           ("reservation", {"cpu": 2, "memory_MB": 1478}),
                           ("reservation", {"cpu": 4, "memory_MB": 1479}),
                           ("reservation", {"cpu": 4, "memory_MB": 1478, "memory_bytes": 1})):
            bad = copy.deepcopy(SPEC)
            bad[key] = value
            with self.subTest(key=key, value=value), self.assertRaises(ValueError):
                observer.validate_spec(bad)
        bad = copy.deepcopy(SPEC)
        bad["command_args"][1] = "bad\0argument"
        with self.assertRaises(ValueError):
            observer.validate_spec(bad)


class MembershipTests(unittest.TestCase):
    def test_wrapper_root_includes_nested_daemon_but_not_host_bazel(self):
        rows, scope = fixture(), membership()
        selected = scope.select(rows)
        self.assertEqual(set(selected), {20, 21, 22})
        self.assertEqual(scope.seed_ids, {(21, 102)})
        self.assertEqual(scope.root_ids, {(20, 101)})
        self.assertEqual(scope.wrapper_ids, {(20, 101)})
        self.assertIn("descendant", selected[22])
        self.assertEqual(scope.seed_observations[(21, 102)]["argv"], COMMAND)
        self.assertEqual(scope.seed_observations[(21, 102)]["cwd"], rows[21]["cwd"])

    def test_exact_argv_without_fresh_sandbox_provenance_is_rejected(self):
        cases = {
            "host-root-impostor": {21: process(21, 1, HOST, 2, startticks=102, argv=COMMAND)},
            "stale": {21: process(21, 1, ACTION, 2, startticks=99, argv=COMMAND)},
            "same-start-tick": {21: process(21, 1, ACTION, 2, startticks=100, argv=COMMAND)},
            "wrong-argv": {21: process(21, 1, ACTION, 2, argv=[COMMAND[0], *COMMAND[1:-1], "other.sum"])},
            "nested-wrapper-argv": {20: process(20, 1, HOST, 1, argv=["linux-sandbox", "--", *COMMAND])},
            "comm-only-wrapper": {
                20: dict(process(20, 1, HOST, 1, startticks=101), comm="linux-sandbox"),
                21: process(21, 20, HOST, 2, startticks=102, argv=COMMAND),
            },
        }
        for label, rows in cases.items():
            with self.subTest(label=label):
                scope, account = membership(), observer.Accounting(100)
                selected = scope.select(rows)
                self.assertFalse(selected)
                account.add(rows, selected, scope.seed_ids, 0)
                report = finish(scope, account)
                self.assertEqual(report["status"], "failed")
                self.assertIsNone(report["memory"]["rss"]["sampled_peak_bytes"])

    def test_distinct_namespace_seed_does_not_grant_namespace_without_wrapper(self):
        rows = {
            21: process(21, 1, ACTION, 2, startticks=102, argv=COMMAND),
            22: process(22, 21, ACTION, 7),
            23: process(23, 1, ACTION, 999),
        }
        scope = membership()
        self.assertEqual(set(scope.select(rows)), {21, 22})
        self.assertEqual(scope.root_ids, {(21, 102)})
        self.assertFalse(scope.wrapper_ids)
        self.assertFalse(scope.namespaces)

    def test_namespace_admission_requires_current_live_wrapper_closure(self):
        rows, scope = fixture(), membership()
        scope.select(rows)
        rows[23] = process(23, 1, ACTION, 4, startticks=104)
        self.assertIn("action-pid-namespace", scope.select(rows)[23])
        after = {
            22: process(22, 1, HOST, 9),
            23: process(23, 1, ACTION, 5, startticks=104),
            24: process(24, 1, ACTION, 999, startticks=105),
        }
        selected = scope.select(after)
        self.assertEqual(set(selected), {22, 23})
        self.assertIn("retained-identity", selected[22])
        self.assertFalse(scope.namespaces)
        self.assertNotIn(24, scope.select({24: after[24]}))

    def test_seed_alone_cannot_extend_historical_namespace(self):
        rows, scope = fixture(), membership()
        scope.select(rows)
        del rows[20]
        rows[21]["ppid"] = 1
        rows[23] = process(23, 1, ACTION, 999, startticks=104)
        self.assertNotIn(23, scope.select(rows))
        self.assertFalse(scope.namespaces)

    def test_host_wrapper_without_current_action_namespace_does_not_reopen_history(self):
        rows, scope = fixture(), membership()
        scope.select(rows)
        after = {20: rows[20], 23: process(23, 1, ACTION, 999, startticks=104)}
        self.assertEqual(set(scope.select(after)), {20})
        self.assertFalse(scope.namespaces)

    def test_nested_sandbox_init_is_retained_as_an_action_wrapper(self):
        rows, scope = fixture(), membership()
        rows[25] = process(25, 20, ACTION, 1, startticks=101,
                           argv=["/tools/linux-sandbox", "--", *COMMAND])
        rows[21]["ppid"] = 25
        rows[22]["ppid"] = 25
        self.assertEqual(set(scope.select(rows)), {20, 21, 22, 25})
        self.assertEqual(scope.root_ids, {(20, 101)})
        self.assertEqual(scope.wrapper_ids, {(20, 101), (25, 101)})
        after = {25: dict(rows[25], ppid=1), 22: rows[22],
                 23: process(23, 1, ACTION, 4, startticks=104)}
        self.assertIn("action-pid-namespace", scope.select(after)[23])
        self.assertIn("retained-identity", scope.select(after)[22])

    def test_zombie_wrapper_cannot_anchor_namespace_or_new_descendants(self):
        rows, scope = fixture(), membership()
        scope.select(rows)
        rows = {20: dict(rows[20], state="Z"),
                23: process(23, 1, ACTION, 999, startticks=104),
                24: process(24, 20, HOST, 999, startticks=104)}
        self.assertEqual(set(scope.select(rows)), {20})
        self.assertFalse(scope.namespaces)

    def test_reparented_known_identity_can_have_proven_new_children(self):
        rows, scope = fixture(), membership()
        scope.select(rows)
        after = {22: process(22, 1, HOST, 9),
                 23: process(23, 22, HOST, 2, startticks=104)}
        selected = scope.select(after)
        self.assertEqual(set(selected), {22, 23})
        self.assertIn("retained-identity", selected[22])
        self.assertIn("descendant", selected[23])

    def test_pid_reuse_does_not_inherit_member_or_wrapper_anchor(self):
        rows, scope = fixture(), membership()
        scope.select(rows)
        self.assertNotIn(22, scope.select({22: process(22, 1, HOST, 999, startticks=200)}))
        reused = {
            20: process(20, 1, ACTION, 999, startticks=200, executable="linux-sandbox"),
            23: process(23, 1, ACTION, 999, startticks=201),
        }
        self.assertFalse(scope.select(reused))
        self.assertFalse(scope.namespaces)
        lifetime = scope.stop_snapshot(reused, [])
        prior = next(row for row in lifetime["identities"] if row["identity"] == (20, 101))
        self.assertEqual(prior["observation"], "pid-reused")
        self.assertIsNone(prior["terminal_exit_status"])

    def test_process_wrapper_allows_host_namespace_nested_bazel(self):
        rows = fixture()
        rows[20]["argv"] = ["/tools/process-wrapper", "--", *COMMAND]
        rows[20]["argv0"] = "/tools/process-wrapper"
        rows[20]["comm"] = "process-wrapper"
        rows[21]["pid_namespace"] = HOST
        rows[22]["pid_namespace"] = HOST
        self.assertEqual(set(membership().select(rows)), {20, 21, 22})

    def test_multiple_concurrent_or_sequential_seeds_fail_closed(self):
        rows = fixture()
        rows[31] = process(31, 1, "pid:[3]", 10, startticks=105, argv=COMMAND)
        scope, account = membership(), observer.Accounting(100)
        selected = scope.select(rows)
        self.assertFalse(selected)
        self.assertEqual(scope.seed_ids, {(21, 102), (31, 105)})
        account.add(rows, selected, scope.seed_ids, 0)
        self.assertEqual(finish(scope, account)["status"], "failed")
        scope, account = membership(), observer.Accounting(100)
        first = fixture()
        account.add(first, scope.select(first), scope.seed_ids, 0)
        self.assertFalse(scope.select({31: rows[31]}))
        self.assertEqual(finish(scope, account)["status"], "failed")


class AccountingTests(unittest.TestCase):
    def test_own_highwater_and_waited_inclusive_estimates_do_not_double_count(self):
        rows, scope, account = fixture(), membership(), observer.Accounting(100)
        first = account.add(rows, scope.select(rows), scope.seed_ids, 0)
        self.assertEqual(first["own_highwater_ticks"], 10)
        self.assertEqual(first["inclusive_overlapping_highwater_ticks"], 10)
        rows[22]["ppid"] = 1
        rows[22]["pid_namespace"] = HOST
        rows[22]["utime_ticks"] = 9
        account.add(rows, scope.select(rows), scope.seed_ids, 4000000000)
        del rows[22]
        rows[21]["utime_ticks"] = 3
        rows[21]["cutime_ticks"] = 9
        last = account.add(rows, scope.select(rows), scope.seed_ids, 8000000000)
        self.assertEqual(last["own_highwater_ticks"], 13)
        self.assertEqual(last["inclusive_overlapping_highwater_ticks"], 22)
        report = finish(scope, account)
        self.assertEqual(report["status"], "scope-qualified-sampled-observation")
        self.assertEqual(report["cpu"]["own_highwater_seconds_lower_bound"], 0.13)
        self.assertEqual(report["cpu"]["inclusive_overlapping_highwater_seconds_estimate"], 0.22)
        self.assertEqual(report["cpu"]["action_seed_inclusive_highwater_seconds_estimate"], 0.12)
        self.assertIsNone(report["cpu"]["final_accounted_seconds"])
        self.assertFalse(report["cpu"]["terminal_accounting_complete"])
        windows = report["cpu"]["eight_second_windows"]
        self.assertEqual(windows["count"], 1)
        self.assertEqual(windows["duration_seconds"], 8)
        peak = windows["peak_by_metric"]["own_highwater_cpus_estimate"]
        self.assertEqual(peak["own_highwater_cpus_estimate"], 0.00375)
        self.assertEqual(report["memory"]["rss"]["sampled_peak_bytes"], 3145728)
        self.assertEqual(report["memory"]["pss"]["sampled_peak_bytes"], 1572864)

    def test_missing_rss_is_not_zero_or_success(self):
        rows, scope, account = fixture(), membership(), observer.Accounting(100)
        for row in rows.values():
            row["rss_bytes"] = None
            row["pss_bytes"] = None
        sample = account.add(rows, scope.select(rows), scope.seed_ids, 0)
        self.assertEqual(sample["rss_missing_members"], 3)
        self.assertIsNone(sample["rss_observed_bytes"])
        report = finish(scope, account)
        self.assertEqual(report["status"], "failed")
        self.assertIsNone(report["memory"]["rss"]["sampled_peak_bytes"])
        self.assertEqual(report["memory"]["rss"]["partial_samples"], 1)

    def test_partial_memory_keeps_missing_members_explicit(self):
        rows, scope, account = fixture(), membership(), observer.Accounting(100)
        rows[22]["rss_bytes"] = None
        for row in rows.values():
            row["pss_bytes"] = None
        sample = account.add(rows, scope.select(rows), scope.seed_ids, 0)
        self.assertEqual(sample["rss_observed_bytes"], 2097152)
        self.assertEqual(sample["rss_missing_members"], 1)
        report = finish(scope, account)
        self.assertIsNone(report["memory"]["rss"]["complete_member_sampled_peak_bytes"])
        self.assertEqual(report["memory"]["rss"]["read_status"], "partial")
        self.assertEqual(report["memory"]["pss"]["read_status"], "unavailable")
        self.assertIsNone(report["memory"]["pss"]["sampled_peak_bytes"])

    def test_live_root_seed_or_descendant_at_stop_is_incomplete(self):
        rows, scope, account = fixture(), membership(), observer.Accounting(100)
        account.add(rows, scope.select(rows), scope.seed_ids, 0)
        report = finish(scope, account, rows)
        self.assertEqual(report["status"], "incomplete")
        self.assertEqual(report["scope_at_stop"]["live_seed_identities"], [(21, 102)])
        self.assertEqual(report["scope_at_stop"]["live_wrapper_identities"], [(20, 101)])
        self.assertEqual(finish(scope, account, {22: rows[22]})["status"], "incomplete")
        for item in report["scope_at_stop"]["identities"]:
            self.assertIsNone(item["terminal_exit_status"])

    def test_unreadable_stop_identity_is_unknown_not_an_exit(self):
        rows, scope, account = fixture(), membership(), observer.Accounting(100)
        account.add(rows, scope.select(rows), scope.seed_ids, 0)
        errors = [{"pid": 21, "file": "stat", "error": "permission denied"}]
        report = finish(scope, account, {}, errors)
        self.assertEqual(report["status"], "incomplete")
        self.assertEqual(report["scope_at_stop"]["unreadable_identities"], [(21, 102)])
        report = finish(scope, account)
        self.assertEqual(report["status"], "scope-qualified-sampled-observation")
        self.assertTrue(all(row["observation"] == "not-observed" for row in report["scope_at_stop"]["identities"]))
        self.assertTrue(all(row["terminal_exit_status"] is None for row in report["scope_at_stop"]["identities"]))

    def test_missing_stop_scan_or_seed_never_qualifies_nonempty_log(self):
        rows, scope, account = fixture(), membership(), observer.Accounting(100)
        account.add(rows, scope.select(rows), scope.seed_ids, 0)
        self.assertEqual(account.summary(scope.seed_ids)["status"], "incomplete")
        empty = observer.Accounting(100)
        empty.add({}, {}, set(), 0)
        self.assertEqual(empty.summary(set())["status"], "failed")


class RuntimeTests(unittest.TestCase):
    def test_ready_follows_method_and_sigterm_forces_final_scan(self):
        with tempfile.TemporaryDirectory(prefix="fill-observer-preflight-") as temp:
            output = Path(temp)
            handlers, scans = {}, []
            context = {
                "observer_identity": OBSERVER, "host_pid_namespace": HOST,
                "observer_start_boot_ticks": START, "observer_start_monotonic_ns": 0,
                "clock_ticks_per_second": 100, "runner_cpu_count": 2,
                "runner_cpu_affinity": [0, 1],
            }

            def scan(*_):
                ready = json.loads((output / "ready.json").read_text())
                self.assertEqual(ready["status"], "ready")
                method = json.loads((output / "fill-resources.raw.jsonl").read_text().splitlines()[0])
                self.assertEqual(method["type"], "method")
                self.assertEqual(method["spec"], SPEC)
                scans.append(True)
                if len(scans) == 1:
                    handlers[signal.SIGTERM](signal.SIGTERM, None)
                    return fixture(), []
                return {}, []

            with mock.patch.object(observer, "observer_context", return_value=context), \
                    mock.patch.object(observer.signal, "signal", side_effect=lambda sig, handler: handlers.setdefault(sig, handler)), \
                    mock.patch.object(observer, "scan_processes", side_effect=scan), \
                    mock.patch.object(observer, "read_memory"), \
                    contextlib.redirect_stdout(io.StringIO()):
                code = observer.observe(SPEC, output)
            self.assertEqual(code, 0)
            self.assertEqual(len(scans), 2)
            raw = [json.loads(line) for line in (output / "fill-resources.raw.jsonl").read_text().splitlines()]
            samples = [row for row in raw if row["type"] == "sample"]
            self.assertFalse(samples[0]["stop_sample"])
            self.assertTrue(samples[-1]["stop_sample"])
            summary = json.loads((output / "fill-resources.summary.json").read_text())
            self.assertEqual(summary["status"], "scope-qualified-sampled-observation")
            self.assertEqual(summary["stop_signal"], "SIGTERM")
            self.assertEqual(summary["external_correlation"]["status"], "required-not-performed")
            self.assertIsNone(summary["cpu"]["final_accounted_seconds"])
            self.assertGreaterEqual(samples[-1]["scan_start_monotonic_ns"], summary["stop_requested_monotonic_ns"])

    def test_sampling_exception_preserves_failed_final_summary(self):
        with tempfile.TemporaryDirectory(prefix="fill-observer-preflight-") as temp:
            context = {
                "observer_identity": OBSERVER, "host_pid_namespace": HOST,
                "observer_start_boot_ticks": START, "observer_start_monotonic_ns": 0,
                "clock_ticks_per_second": 100, "runner_cpu_count": 2,
                "runner_cpu_affinity": [0, 1],
            }
            with mock.patch.object(observer, "observer_context", return_value=context), \
                    mock.patch.object(observer.signal, "signal"), \
                    mock.patch.object(observer, "scan_processes", side_effect=OSError("synthetic scan failure")), \
                    contextlib.redirect_stdout(io.StringIO()):
                code = observer.observe(SPEC, temp)
            self.assertEqual(code, 1)
            output = Path(temp)
            summary = json.loads((output / "fill-resources.summary.json").read_text())
            self.assertEqual(summary["status"], "failed")
            self.assertEqual(summary["runtime_error"]["exception_type"], "OSError")
            self.assertIsNone(summary["scope_at_stop"])
            raw = [json.loads(line) for line in (output / "fill-resources.raw.jsonl").read_text().splitlines()]
            self.assertEqual(raw[-1]["type"], "observer-error")
            self.assertEqual(raw[-1]["exception_type"], "OSError")

    def test_create_once_output_rejects_existing_artifacts_without_truncation(self):
        for name in ("ready.json", "fill-resources.raw.jsonl", "fill-resources.summary.json"):
            with self.subTest(name=name), tempfile.TemporaryDirectory(prefix="fill-observer-preflight-") as temp:
                output = Path(temp)
                existing = output / name
                existing.write_text("preserve-exactly\n")
                with self.assertRaises(FileExistsError):
                    observer.observe(SPEC, output)
                self.assertEqual(existing.read_text(), "preserve-exactly\n")
                self.assertEqual({path.name for path in output.iterdir()}, {name})

    def test_atomic_json_create_once_preserves_prior_value(self):
        with tempfile.TemporaryDirectory(prefix="fill-observer-preflight-") as temp:
            path = Path(temp) / "ready.json"
            observer.write_json_once(path, {"status": "ready"})
            with self.assertRaises(FileExistsError):
                observer.write_json_once(path, {"status": "wrong"})
            self.assertEqual(json.loads(path.read_text()), {"status": "ready"})
            self.assertEqual({entry.name for entry in path.parent.iterdir()}, {"ready.json"})

    def test_wrong_cli_or_spec_creates_no_observation(self):
        with contextlib.redirect_stderr(io.StringIO()):
            self.assertEqual(observer.main([]), 2)
        with tempfile.TemporaryDirectory(prefix="fill-observer-preflight-") as temp:
            root = Path(temp)
            bad = root / "bad.json"
            bad.write_text(json.dumps({"command_args": ["gazellefill"]}))
            output = root / "output"
            with contextlib.redirect_stderr(io.StringIO()):
                self.assertEqual(observer.main(["observe", str(bad), str(output)]), 2)
            self.assertFalse(output.exists())


@unittest.skipUnless(LIVE_PROCESS, "enable --live-process for one disposable /proc read")
class LiveReadTests(unittest.TestCase):
    def test_disposable_process_memory_and_identity_read(self):
        child = subprocess.Popen(
            [sys.executable, "-B", "-c",
             'import sys; memory=bytearray(1024*1024); print("ready", flush=True); sys.stdin.buffer.read(1)'],
            stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True,
        )
        try:
            self.assertEqual(child.stdout.readline().strip(), "ready")
            row = observer.read_stat(child.pid)
            errors = []
            observer.read_memory(row, errors)
            self.assertGreater(row["rss_bytes"], 0)
            if row["pss_bytes"] is None:
                self.assertTrue(any(item["file"] == "smaps_rollup" for item in errors), errors)
            else:
                self.assertGreater(row["pss_bytes"], 0)
            self.assertGreaterEqual(row["memory_read_end_monotonic_ns"], row["memory_read_start_monotonic_ns"])
            self.assertEqual(observer.identity(observer.read_stat(child.pid)), observer.identity(row))
        finally:
            child.communicate("x", timeout=5)
        self.assertEqual(child.returncode, 0)


if __name__ == "__main__":
    unittest.main(argv=[arg for arg in sys.argv if arg != "--live-process"], verbosity=2)

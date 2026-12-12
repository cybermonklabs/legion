"""Parser/privacy/identity controls. Hosted capability probes are never executed."""
import contextlib
import hashlib
import importlib.util
import io
import json
import os
from pathlib import Path
from types import SimpleNamespace
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

sys.dont_write_bytecode = True
HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("pi_control_test_subject", HERE / "pi-control-observation.py")
observation = importlib.util.module_from_spec(spec)
spec.loader.exec_module(observation)
MARKER = "synthetic-private-marker"
OK = {"coverage": "complete", "exit_status": 0, "reason": None}
UNSUPPORTED = {"coverage": "unsupported", "exit_status": 1, "failure_class": "permission"}


class TemporaryControl(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory(prefix="pi-control-unit-", dir=os.environ.get("TEST_TMPDIR") or os.environ["TMPDIR"])
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)
        self.out = self.root / "private-out"
        (self.out / "ownership").mkdir(parents=True)
        self.environment = mock.patch.dict(os.environ, RUNNER_TEMP=str(self.root), GITHUB_EVENT_NAME="workflow_dispatch", GITHUB_REF=observation.REF)
        self.environment.start()
        self.addCleanup(self.environment.stop)

    def safe(self, name):
        return json.loads((observation.safe_dir() / name).read_text())


class ParserControls(unittest.TestCase):
    def test_events_decode_ipv4_ipv6_scope_and_unknown_result(self):
        for line, scope, loopback, dns in (
            (b"E connect 23 900 100 1 4 127.0.0.1 4222\n", "bazel-descendant", True, False),
            (b"E sendto 24 901 101 2 6 2001:db8::1 53\n", "runner", False, True),
        ):
            row = observation.decode_event(line)
            self.assertEqual(row["scope"], scope)
            self.assertEqual(row["loopback"], loopback)
            self.assertEqual(row["dns_port"], dns)
            self.assertEqual(row["result"], "attempt-only; syscall return not observed")
            self.assertEqual(row["start_boot_ns"], 100 if row["pid"] == 23 else 101)

    def test_events_reject_payloads_unknown_scope_family_and_ports(self):
        valid = b"E connect 23 900 100 1 4 127.0.0.1 4222\n"
        for line in (valid + MARKER.encode(), valid.replace(b"4222", b"65536"),
                     valid.replace(b"1 4", b"3 4"), valid.replace(b"1 4", b"1 6"),
                     valid.replace(b"127.0.0.1", b"example.invalid"), b"TRACE " + MARKER.encode()):
            with self.subTest(line=line), self.assertRaises(ValueError):
                observation.decode_event(line)

    def test_native_cases_keep_only_names_status_and_finite_timing(self):
        raw = (f'<testsuites tests="3"><testsuite name="native"><testcase name="works" time="0.25" private="{MARKER}">'
               f'<system-out>{MARKER}</system-out></testcase><testcase name="fails" time="1"><failure message="{MARKER}">{MARKER}</failure>'
               '</testcase><testcase name="skips" time="0"><skipped/></testcase></testsuite></testsuites>').encode()
        rows = observation.decode_cases(raw, 7)
        self.assertEqual([row["status"] for row in rows], ["pass", "fail", "skip"])
        self.assertEqual(rows[0], {"action": 7, "name": "native > works", "seconds": 0.25, "status": "pass"})
        self.assertNotIn(MARKER, json.dumps(rows))
        for time_value in ("NaN", "inf", "-1"):
            with self.assertRaises(ValueError):
                observation.decode_cases(raw.replace(b'0.25', time_value.encode()), 1)
        with self.assertRaises(ValueError):
            observation.decode_cases(b'<!DOCTYPE testsuites><testsuites/>', 1)
        with mock.patch.object(observation, "MAX_CASES", 2), self.assertRaises(ValueError):
            observation.decode_cases(raw, 1)

    def test_barrier_unavailability_is_unknown_not_false(self):
        row = {"command_status": 124, "expected_incarnation": "23:42", "observed_incarnation": "", "argv": [MARKER], "diagnostic": MARKER}
        reduced = observation.server_observation(row, "terminal")
        self.assertIsNone(reduced["established"])
        self.assertNotIn(MARKER, json.dumps(reduced))
        row.update(command_status=0, observed_incarnation="23:42")
        self.assertTrue(observation.server_observation(row, "terminal")["established"])
        row["observed_incarnation"] = "23:43"
        self.assertFalse(observation.server_observation(row, "terminal")["established"])
        row["observed_incarnation"] = MARKER
        self.assertIsNone(observation.server_observation(row, "terminal")["established"])

    def test_reused_pid_never_receives_probe_signal(self):
        with mock.patch.object(observation, "same", return_value=False), mock.patch.object(observation.os, "pidfd_open") as opened:
            self.assertEqual(observation.owned_stop({"pid": 42, "start_ticks": 8}), "already-exited-or-replaced")
            opened.assert_not_called()
        with mock.patch.object(observation, "same", side_effect=[True, False]), mock.patch.object(observation.os, "pidfd_open", return_value=999), mock.patch.object(observation.os, "close"), mock.patch.object(observation.signal, "pidfd_send_signal") as sent:
            self.assertEqual(observation.owned_stop({"pid": 42, "start_ticks": 8}), "already-exited-or-replaced")
            sent.assert_not_called()

    def test_owned_pidfd_receives_term_and_is_closed(self):
        watcher = mock.Mock()
        watcher.poll.return_value = [(999, observation.select.POLLIN)]
        with mock.patch.object(observation, "same", return_value=True), mock.patch.object(observation.os, "pidfd_open", return_value=999) as opened, mock.patch.object(observation.os, "close") as closed, mock.patch.object(observation.select, "poll", return_value=watcher), mock.patch.object(observation.signal, "pidfd_send_signal") as sent:
            self.assertEqual(observation.owned_stop({"pid": 42, "start_ticks": 8}), "exited")
        opened.assert_called_once_with(42)
        sent.assert_called_once_with(999, observation.signal.SIGTERM)
        closed.assert_called_once_with(999)


class SocketControls(unittest.TestCase):
    def test_socket_tables_drop_unix_names_and_keep_typed_endpoints(self):
        raw = {
            "tcp": b"header\n0: 0100007F:1234 3500007F:0035 01 0:0 0:0 0 1000 0 123\n",
            "unix": ("header\n000: 00000002 00000000 00010000 0001 01 456 /" + MARKER + "\n").encode(),
        }
        with mock.patch.object(observation, "read", side_effect=lambda path, limit: raw.get(Path(path).name, b"header\n")):
            rows = observation.socket_table(42)
        self.assertEqual(rows[123]["remote_address"], "127.0.0.53")
        self.assertEqual(rows[123]["remote_port"], 53)
        self.assertEqual(rows[456]["name_kind"], "pathname")
        self.assertNotIn(MARKER, json.dumps(rows))

    def test_one_namespace_table_is_reused_for_each_owned_process_sample(self):
        tables = {}
        with mock.patch.object(observation, "incarnation", return_value={"pid": 42, "start_ticks": 9}), mock.patch.object(observation, "namespace", return_value=100), mock.patch.object(observation, "same", return_value=True), mock.patch.object(Path, "iterdir", return_value=[Path("/synthetic/fd/3")]), mock.patch.object(observation.os, "readlink", return_value="socket:[123]"), mock.patch.object(observation, "socket_table", return_value={123: {"inode": 123}}) as read_table:
            self.assertEqual(observation.sockets(42, tables), [{"inode": 123}])
            self.assertEqual(observation.sockets(43, tables), [{"inode": 123}])
            read_table.assert_called_once_with(42, include_unix=True)

    def test_native_sampling_does_not_read_unix_table(self):
        calls = []
        def read_table(path, limit):
            calls.append(Path(path).name)
            return b"header\n"
        with mock.patch.object(observation, "read", side_effect=read_table):
            self.assertEqual(observation.socket_table(42, include_unix=False), {})
        self.assertEqual(calls, ["tcp", "tcp6", "udp", "udp6"])


class ProcessControls(unittest.TestCase):
    def test_root_field_denials_preserve_incarnation_and_cgroups(self):
        identity = {"pid": 42, "parent": 1, "start_ticks": 9}
        groups = [{"hierarchy": 0, "controllers": [], "path": "/system.slice/docker.service"}]
        with mock.patch.object(observation, "incarnation", return_value=identity), mock.patch.object(observation, "same", return_value=True), mock.patch.object(observation, "cgroups", return_value=groups), mock.patch.object(observation, "namespace", side_effect=PermissionError(13, MARKER)), mock.patch.object(observation.os, "readlink", side_effect=PermissionError(13, MARKER)):
            row = observation.process_fact(42)
        self.assertEqual(row["pid"], 42)
        self.assertEqual(row["start_ticks"], 9)
        self.assertEqual(row["cgroups"], groups)
        for field in ("netns_inode", "executable_kind"):
            self.assertIsNone(row[field])
            self.assertEqual(row["field_coverage"][field], {"coverage": "unsupported", "class": "os-error", "errno": 13})
        self.assertEqual(row["field_coverage"]["cgroups"]["coverage"], "complete")
        self.assertNotIn(MARKER, json.dumps(row))

    def test_permission_denied_group_signal_uses_exact_owned_identity(self):
        owner = {"pid": 42, "parent": 40, "start_ticks": 9}
        process = SimpleNamespace(pid=42)
        with mock.patch.object(observation.os, "getpid", return_value=40), mock.patch.object(observation, "incarnation", return_value={"pid": 40, "start_ticks": 7}), mock.patch.object(observation, "same", return_value=True), mock.patch.object(observation.os, "getpgid", return_value=42), mock.patch.object(observation.os, "getsid", return_value=42), mock.patch.object(observation.os, "killpg", side_effect=PermissionError(1, MARKER)), mock.patch.object(observation.subprocess, "run", return_value=SimpleNamespace(returncode=0)) as privileged:
            row = observation.signal_owned_group(process, owner, observation.signal.SIGINT)
        self.assertEqual(row["coverage"], "complete")
        self.assertEqual(row["method"], "privileged-owned-session")
        words = privileged.call_args.args[0]
        self.assertEqual(words[words.index("--controller") + 1], "40:7")
        self.assertEqual(words[words.index("--child") + 1], "42:9")
        self.assertEqual(words[words.index("--number") + 1], "2")
        self.assertEqual(privileged.call_args.kwargs["timeout"], 3)
        self.assertNotIn(MARKER, json.dumps(row))

    def test_failed_privileged_shutdown_keeps_every_wait_bounded(self):
        process = mock.Mock(pid=42)
        process.poll.return_value = None
        process.wait.side_effect = subprocess.TimeoutExpired("synthetic", 2)
        with mock.patch.object(observation, "signal_owned_group", return_value={"coverage": "error", "reason": "permission"}):
            row = observation.stop_process(process, {"pid": 42}, observation.signal.SIGINT, 3)
        self.assertEqual(process.wait.call_args_list, [mock.call(timeout=3), mock.call(timeout=2)])
        self.assertEqual(row["coverage"], "error")
        self.assertIsNone(row["exit_status"])

    def test_known_sudo_child_uses_pinned_tree_even_if_group_signal_would_succeed(self):
        owner = {"pid": 42, "parent": 40, "start_ticks": 9, "privileged": True}
        with mock.patch.object(observation.os, "getpid", return_value=40), mock.patch.object(observation, "same", return_value=True), mock.patch.object(observation.os, "killpg") as sent, mock.patch.object(observation, "privileged_owned_signal", return_value={"coverage": "complete"}) as privileged:
            self.assertEqual(observation.signal_owned_group(SimpleNamespace(pid=42), owner, 15)["coverage"], "complete")
        sent.assert_not_called()
        privileged.assert_called_once_with(owner, 15)

    def test_privileged_shutdown_refuses_foreign_reused_or_non_session_child(self):
        args = SimpleNamespace(controller="40:7", child="42:9", number=15)
        for kind in ("foreign-controller", "reused-child", "foreign-parent", "wrong-group", "wrong-session"):
            with self.subTest(kind=kind):
                chain = [] if kind == "foreign-controller" else [{"pid": 40, "start_ticks": 7}]
                child = {"pid": 42, "parent": 41 if kind == "foreign-parent" else 40, "start_ticks": 10 if kind == "reused-child" else 9}
                with mock.patch.object(observation.os, "geteuid", return_value=0), mock.patch.object(observation, "ancestry", return_value=chain), mock.patch.object(observation, "incarnation", return_value=child), mock.patch.object(observation.os, "pidfd_open", return_value=99), mock.patch.object(observation.os, "close"), mock.patch.object(observation.os, "getpgid", return_value=41 if kind == "wrong-group" else 42), mock.patch.object(observation.os, "getsid", return_value=41 if kind == "wrong-session" else 42), mock.patch.object(observation.os, "killpg") as group_signal, mock.patch.object(observation.signal, "pidfd_send_signal") as sent:
                    with self.assertRaises(ValueError):
                        observation.stop_owned_group(args)
                    group_signal.assert_not_called()
                    sent.assert_not_called()

    def test_privileged_shutdown_signals_only_pinned_owned_descendants(self):
        args = SimpleNamespace(controller="40:7", child="42:9", number=15)
        children = [{"pid": 42, "parent": 40, "start_ticks": 9}, {"pid": 43, "parent": 42, "start_ticks": 10}, {"pid": 44, "parent": 42, "start_ticks": 11}]
        with mock.patch.object(observation.os, "geteuid", return_value=0), mock.patch.object(observation, "ancestry", return_value=[{"pid": 40, "start_ticks": 7}]), mock.patch.object(observation, "incarnation", return_value=children[0]), mock.patch.object(observation, "descendants", return_value=children), mock.patch.object(observation, "same", side_effect=[True, True, False]), mock.patch.object(observation.os, "pidfd_open", side_effect=[90, 91, 92, 93]), mock.patch.object(observation.os, "close") as closed, mock.patch.object(observation.os, "getpgid", return_value=42), mock.patch.object(observation.os, "getsid", return_value=42), mock.patch.object(observation.signal, "pidfd_send_signal") as sent:
            self.assertEqual(observation.stop_owned_group(args), 0)
        self.assertEqual(sent.call_args_list, [mock.call(92, 15), mock.call(91, 15)])
        self.assertEqual({call.args[0] for call in closed.call_args_list}, {90, 91, 92, 93})


class CommandControls(unittest.TestCase):
    def test_real_entrypoint_help_builds_every_subparser(self):
        result = subprocess.run([sys.executable, "-B", str(HERE / "pi-control-observation.py"), "--help"],
                                cwd=HERE, capture_output=True, text=True, timeout=10)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("namespace-inner", result.stdout)
        self.assertEqual(result.stderr, "")

    def test_real_entrypoint_refuses_other_refs_without_echoing_private_values(self):
        environment = {**os.environ, "GITHUB_REF": "refs/heads/not-capture", "GITHUB_EVENT_NAME": "workflow_dispatch"}
        for words, diagnostic in (
            (["prepare", "--out", MARKER], "pi-control-observation: unavailable typed observation\n"),
            (["prepare", "--out", MARKER, "--unknown=" + MARKER], "pi-ownership-diagnostics: invalid invocation\n"),
        ):
            with self.subTest(words=words):
                result = subprocess.run([sys.executable, "-B", str(HERE / "pi-control-observation.py"), *words],
                                        cwd=HERE, env=environment, capture_output=True, text=True, timeout=10)
                self.assertEqual(result.returncode, 2, result.stderr)
                self.assertEqual(result.stdout, "")
                self.assertEqual(result.stderr, diagnostic)
                self.assertNotIn(MARKER, result.stdout + result.stderr)

    def test_command_failure_is_typed_without_retaining_stderr(self):
        result, raw = observation.command([sys.executable, "-c", "import sys; print('Permission denied: " + MARKER + "', file=sys.stderr); sys.exit(1)"])
        self.assertEqual(result["coverage"], "unsupported")
        self.assertEqual(result["failure_class"], "permission")
        self.assertEqual(raw, b"")
        self.assertNotIn(MARKER, json.dumps(result))

    def test_command_pipe_limit_is_an_error_not_a_capability_false(self):
        with mock.patch.object(observation, "LIMIT", 64):
            result, raw = observation.command([sys.executable, "-c", "import sys; sys.stderr.write('x' * 4096)"])
        self.assertEqual(result["coverage"], "error")
        self.assertEqual(result["reason"], "output-limit")
        self.assertEqual(raw, b"")


class BindingControls(TemporaryControl):
    def setUp(self):
        super().setUp()
        self.client = self.root / "bazel-input"
        self.client.write_bytes(b"synthetic-bazel-bytes")
        self.identity = {"entry": "pi-envoy-1", "plan_sha256": "selection", "head": "a" * 40,
                         "run_id": "4242", "run_attempt": "1", "unretained": MARKER}
        (self.out / "invocation.json").write_text(json.dumps(self.identity))
        (self.out / "selection.json").write_text(json.dumps({"entry": "pi-envoy-1", "selection": "selection", "labels": [observation.LABEL]}))
        (self.out / "targets.txt").write_text(observation.LABEL + "\n")
        self.environment2 = mock.patch.dict(os.environ, GITHUB_SHA="a" * 40, GITHUB_RUN_ID="4242", GITHUB_RUN_ATTEMPT="1",
                                           PI_OWNERSHIP_REAL_BAZEL=str(self.client), BAZELISK_VERIFY_SHA256=hashlib.sha256(self.client.read_bytes()).hexdigest(),
                                           SYNTHETIC_PRIVATE=MARKER)
        self.environment2.start()
        self.addCleanup(self.environment2.stop)
        self.words = ["--host_jvm_args=-Dsynthetic=" + MARKER, "test", "--config=ci", *observation.pilot.CONTROLS, "--target_pattern_file=private-path"]

    def bind(self):
        with mock.patch.object(observation.pilot, "capture"), mock.patch.object(observation.pilot, "require_pilot"), mock.patch.object(observation, "source_hashes", return_value={"source": "b" * 64}), contextlib.redirect_stdout(io.StringIO()):
            return observation.bind(SimpleNamespace(out=str(self.out), words=self.words))

    def test_binding_exports_no_environment_or_argument_records(self):
        self.assertEqual(self.bind(), 0)
        row = self.safe("source.json")
        self.assertNotIn(MARKER, json.dumps(row))
        self.assertEqual(row["architecture"], "x86-64")
        self.assertEqual(row["runner"], "ubuntu-24.04")
        self.assertTrue(row["capture_only"])
        self.assertTrue(row["proves_no_check"])
        self.assertNotIn("environment", row)
        self.assertNotIn("argv", row)

    def test_binding_refuses_other_run_head_selection_and_client(self):
        for key, value in (("head", "b" * 40), ("run_id", "9999"), ("run_attempt", "2"), ("plan_sha256", "other"), ("entry", "other-1")):
            with self.subTest(key=key):
                changed = {**self.identity, key: value}
                (self.out / "invocation.json").write_text(json.dumps(changed))
                with self.assertRaises(ValueError):
                    self.bind()
        (self.out / "invocation.json").write_text(json.dumps(self.identity))
        self.client.write_bytes(b"changed-bazel")
        with self.assertRaises(ValueError):
            self.bind()

    def test_binding_refuses_narrowed_or_reordered_native_controls(self):
        for words in (["test", "--config=ci", "--test_filter=one"], ["test", "--config=ci", *reversed(observation.pilot.CONTROLS)]):
            self.words = words
            with self.assertRaises(ValueError):
                self.bind()


class CapabilityControls(TemporaryControl):
    def test_docker_keeps_daemon_and_attempts_host_after_bridge_field_failure(self):
        calls, requested, identifiers = [], {}, []
        image = "example.invalid/canary@sha256:" + "a" * 64

        def execute(words, seconds=5, data=None, cwd=None):
            calls.append((words, data))
            if words[:2] == ["systemctl", "show"]:
                return OK, b"LoadState=loaded\nActiveState=active\nSubState=running\nMainPID=40\n"
            if words[:2] == ["docker", "info"]:
                return OK, json.dumps({"CgroupDriver": "systemd", "CgroupVersion": "2", "Driver": "overlay2", "ServerVersion": "29.0.1", "HTTPProxy": MARKER, "Name": MARKER}).encode()
            if words[0] in ("iptables", "ip6tables"):
                return OK, (words[0] + " v1.8.10 (nf_tables)\n").encode()
            if words[0] == "sudo":
                return UNSUPPORTED, b""
            if words[0] == "bash":
                return OK, json.dumps({"images": {"judge": image}, "unretained": MARKER}).encode()
            if words[:2] == ["docker", "create"]:
                name = next(word.split("=", 1)[1] for word in words if word.startswith("--name="))
                token = next(word.split("=", 2)[2] for word in words if word.startswith("--label="))
                identifier = str(len(requested) + 1) * 64
                requested[name] = (token, identifier)
                identifiers.append(identifier)
                return OK, (identifier + "\n").encode()
            if words[:2] == ["docker", "inspect"]:
                if words[-1] in requested:
                    token, identifier = requested[words[-1]]
                    return OK, (identifier + " " + token + "\n").encode()
                return OK, (str(40 + int(words[-1][0])) + "\n").encode()
            return OK, b""

        def process(pid):
            if pid == 41:
                raise PermissionError(13, MARKER)
            return {"pid": pid, "start_ticks": 9, "cgroups": [{"hierarchy": 0, "controllers": [], "path": "/system.slice/docker.service"}],
                    "netns_inode": None, "executable_kind": None,
                    "field_coverage": {"netns_inode": {"coverage": "unsupported"}, "executable_kind": {"coverage": "unsupported"}}}

        with mock.patch.object(observation, "command", side_effect=execute), mock.patch.object(observation, "process_fact", side_effect=process), mock.patch.object(observation, "ancestry", return_value=[]), mock.patch.dict(os.environ, DOCKER_IMAGES_JSON=json.dumps({"judge": image})):
            result = observation.docker_facts()
        self.assertNotIn(MARKER, json.dumps(result))
        self.assertIsNone(result["matching"][0]["match_works_for_traffic"])
        self.assertEqual([row["network_mode"] for row in result["containers"]], ["bridge", "host"])
        self.assertEqual(len([words for words, _ in calls if words[:2] == ["docker", "rm"]]), 2)
        self.assertEqual([words[-1] for words, _ in calls if words[:2] == ["docker", "rm"]], identifiers)
        self.assertEqual(result["daemon"]["pid"], 40)
        self.assertIsNone(result["daemon_is_systemd_mainpid"])
        self.assertEqual(result["containers"][0]["error"]["errno"], 13)
        self.assertEqual(result["containers"][1]["process"]["pid"], 42)
        self.assertTrue(result["containers"][1]["same_cgroup_as_daemon"])
        validations = [(words, data) for words, data in calls if words[0] == "sudo"]
        self.assertEqual(len(validations), 4)
        for words, data in validations:
            self.assertIn("--test", words)
            self.assertIn("--noflush", words)
            self.assertNotIn(b"-F", data)
        self.assertFalse(result["rule_installed"])
        self.assertFalse(result["traffic_enforcement_proven"])


class NamespaceControls(TemporaryControl):
    def setUp(self):
        super().setUp()
        self.args = SimpleNamespace(probe=str(self.root), bazel="/synthetic/bazel", uid=1000, gid=1000, host_netns=100)
        self.client = {"pid": 41, "start_ticks": 8, "netns_inode": 200}
        self.server = {"pid": 42, "parent": 1, "start_ticks": 9, "netns_inode": 200}
        self.calls = []
        self.write_pidfile(self.root)
        patches = {
            "command": mock.patch.object(observation, "command", side_effect=self.execute),
            "process": mock.patch.object(observation, "process_fact", side_effect=lambda pid: dict(self.server) if pid == 42 else {"pid": pid, "start_ticks": 7, "netns_inode": 200}),
            "same": mock.patch.object(observation, "same", return_value=True),
            "incarnation": mock.patch.object(observation, "incarnation", side_effect=lambda pid: {"pid": pid, "start_ticks": self.server["start_ticks"]}),
            "namespace": mock.patch.object(observation, "namespace", return_value=100),
            "stopped": mock.patch.object(observation, "owned_stop", return_value="exited"),
            "setgroups": mock.patch.object(observation.os, "setgroups"),
            "setgid": mock.patch.object(observation.os, "setgid"),
            "setuid": mock.patch.object(observation.os, "setuid"),
            "signals": mock.patch.object(observation.signal, "signal"),
            "bazel": mock.patch.dict(os.environ, PI_OWNERSHIP_REAL_BAZEL="/synthetic/bazel"),
        }
        for name, patch in patches.items():
            setattr(self, name, patch.start())
            self.addCleanup(patch.stop)

    def write_pidfile(self, root, pid=42):
        path = root / "output/server/server.pid.txt"
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(str(pid) + "\n")
        return path

    def execute(self, words, seconds=5, data=None, cwd=None):
        self.calls.append(words)
        if "server_pid" in words:
            return {**OK, "process": self.client}, b"42\n"
        if "test" in words:
            self.assertTrue((Path(cwd) / "owned-server.json").is_file())
            (Path(cwd) / "test-identity.json").write_text(json.dumps({"pid": 43, "start_ticks": 10, "netns_inode": 200}))
            return {**OK, "process": self.client}, b""
        return OK, b""

    def assert_unowned_inner(self):
        self.assertEqual(observation.namespace_inner(self.args), 0)
        result = json.loads((self.root / "namespace-result.json").read_text())
        self.assertNotEqual(result["coverage"], "complete")
        self.assertFalse(any("test" in words or "shutdown" in words for words in self.calls))
        self.assertFalse((self.root / "owned-server.json").exists())
        self.assertNotIn("server", result)
        self.assertNotIn("server_cleanup", result)
        self.assertNotIn("shutdown", result)
        self.stopped.assert_not_called()

    def test_failed_preload_still_attempts_real_namespace_entry(self):
        calls = []
        def execute(words, seconds=5, data=None, cwd=None):
            calls.append(words)
            return UNSUPPORTED, b""
        with mock.patch.object(observation, "command", side_effect=execute), mock.patch.object(observation, "namespace", return_value=100), mock.patch.dict(os.environ, PI_OWNERSHIP_REAL_BAZEL="/synthetic/bazel"):
            result = observation.namespace_facts()
        self.assertTrue(any(words[:3] == ["sudo", "-n", "unshare"] for words in calls))
        self.assertIsNone(result["private_namespace"])
        self.assertIsNone(result["same_server_barrier"])
        self.assertEqual(result["coverage"], "unsupported")
        self.assertFalse(any(path.name.startswith("pi-control-netns-") for path in self.root.iterdir()))
        self.assertFalse(any("shutdown" in words for words in calls))
        self.stopped.assert_not_called()

    def test_namespace_rejects_a_host_server_before_running_probe_test(self):
        self.server["netns_inode"] = 100
        self.assert_unowned_inner()

    def test_namespace_rejects_a_host_controller_before_starting_bazel(self):
        self.process.side_effect = lambda pid: {"pid": pid, "start_ticks": 7, "netns_inode": 100}
        self.assert_unowned_inner()
        self.assertFalse(any("server_pid" in words for words in self.calls))

    def test_namespace_rejects_missing_client_wrong_namespace_old_or_changed_server(self):
        original = dict(self.client)
        for kind in ("missing-client", "host-client", "old-server", "changed-server"):
            with self.subTest(kind=kind):
                self.client = None if kind == "missing-client" else dict(original)
                if kind == "host-client":
                    self.client["netns_inode"] = 100
                self.server["start_ticks"] = 6 if kind == "old-server" else 9
                self.same.return_value = kind != "changed-server"
                self.calls.clear()
                self.assert_unowned_inner()

    def test_namespace_rejects_missing_mismatched_or_symlinked_probe_pidfile(self):
        path = self.root / "output/server/server.pid.txt"
        for kind in ("missing", "mismatched", "symlinked"):
            with self.subTest(kind=kind):
                path.unlink(missing_ok=True)
                if kind == "mismatched":
                    path.write_text("99\n")
                elif kind == "symlinked":
                    other = self.root / "unowned-server.pid"
                    other.write_text("42\n")
                    path.symlink_to(other)
                self.calls.clear()
                self.assert_unowned_inner()

    def test_owned_namespace_success_publishes_before_test_and_cleans_exact_server(self):
        self.assertEqual(observation.namespace_inner(self.args), 0)
        result = json.loads((self.root / "namespace-result.json").read_text())
        record = json.loads((self.root / "owned-server.json").read_text())
        self.assertEqual(result["coverage"], "complete")
        self.assertTrue(result["private_namespace"])
        self.assertTrue(result["same_server_barrier"])
        self.assertEqual(record["pid"], 42)
        self.assertEqual(record["start_ticks"], 9)
        self.assertEqual(record["netns_inode"], 200)
        self.assertEqual(record["probe"], {"device": self.root.stat().st_dev, "inode": self.root.stat().st_ino})
        self.stopped.assert_called_once_with(record)
        self.assertEqual(result["server_cleanup"], "exited")
        self.assertFalse(any("shutdown" in words for words in self.calls))

    def test_owned_namespace_interruption_still_cleans_exact_server(self):
        def execute(words, seconds=5, data=None, cwd=None):
            if "test" in words:
                self.assertTrue((self.root / "owned-server.json").is_file())
                raise InterruptedError()
            return self.execute(words, seconds, data, cwd)
        self.command.side_effect = execute
        self.assertEqual(observation.namespace_inner(self.args), 0)
        record = json.loads((self.root / "owned-server.json").read_text())
        result = json.loads((self.root / "namespace-result.json").read_text())
        self.stopped.assert_called_once_with(record)
        self.assertEqual(result["server_cleanup"], "exited")
        self.assertNotEqual(result["coverage"], "complete")
        self.assertFalse(any("shutdown" in words for words in self.calls))


    def test_cancellation_reaps_only_the_recorded_namespace_server(self):
        records = []
        def execute(words, seconds=5, data=None, cwd=None):
            self.calls.append(words)
            if words[:3] == ["sudo", "-n", "unshare"]:
                root = Path(words[words.index("--probe") + 1])
                self.write_pidfile(root)
                record = observation.probe_server(root, 42, self.client, 200)
                records.append(record)
                observation.diag.save(root / "owned-server.json", record)
                raise observation.CaptureCancelled(15)
            return UNSUPPORTED, b""
        self.command.side_effect = execute
        with self.assertRaises(observation.CaptureCancelled):
            observation.namespace_facts()
        self.stopped.assert_called_once_with(records[0])
        self.assertFalse(any("shutdown" in words for words in self.calls))
        self.assertFalse(any(path.name.startswith("pi-control-netns-") for path in self.root.iterdir()))

    def test_outer_cancellation_never_authorizes_an_unproven_record(self):
        for kind in ("host-server", "missing-client", "foreign-probe", "changed-incarnation", "wrong-pidfile", "changed-namespace"):
            with self.subTest(kind=kind):
                self.server.update(start_ticks=9, netns_inode=200)
                self.calls.clear()
                def execute(words, seconds=5, data=None, cwd=None):
                    self.calls.append(words)
                    if words[:3] == ["sudo", "-n", "unshare"]:
                        root = Path(words[words.index("--probe") + 1])
                        self.write_pidfile(root)
                        record = observation.probe_server(root, 42, self.client, 200)
                        if kind == "host-server":
                            record["netns_inode"] = 100
                        elif kind == "missing-client":
                            del record["client"]
                        elif kind == "foreign-probe":
                            record["probe"]["inode"] += 1
                        elif kind == "changed-incarnation":
                            self.server["start_ticks"] += 1
                        elif kind == "wrong-pidfile":
                            self.write_pidfile(root, 99)
                        else:
                            self.server["netns_inode"] = 300
                        observation.diag.save(root / "owned-server.json", record)
                        raise observation.CaptureCancelled(15)
                    return UNSUPPORTED, b""
                self.command.side_effect = execute
                with self.assertRaises(observation.CaptureCancelled):
                    observation.namespace_facts()
                self.stopped.assert_not_called()
                self.assertFalse(any("shutdown" in words for words in self.calls))
                self.assertFalse(any(path.name.startswith("pi-control-netns-") for path in self.root.iterdir()))

    def test_preload_never_builds_or_cleans_an_unproven_server(self):
        for kind in ("missing-client", "wrong-namespace", "old-server", "wrong-pidfile"):
            with self.subTest(kind=kind):
                self.server.update(start_ticks=9, netns_inode=200 if kind == "wrong-namespace" else 100)
                self.calls.clear()
                def execute(words, seconds=5, data=None, cwd=None):
                    self.calls.append(words)
                    if "server_pid" in words:
                        self.write_pidfile(Path(cwd), 99 if kind == "wrong-pidfile" else 42)
                        client = None if kind == "missing-client" else {**self.client, "netns_inode": 100}
                        if kind == "old-server":
                            self.server["start_ticks"] = 6
                        return {**OK, "process": client}, b"42\n"
                    return UNSUPPORTED, b""
                self.command.side_effect = execute
                result = observation.namespace_facts()
                self.assertIn("preload_error", result)
                self.assertNotIn("preload_server", result)
                self.assertNotIn("preload_server_cleanup", result)
                self.stopped.assert_not_called()
                self.assertFalse(any("build" in words or "shutdown" in words for words in self.calls))
                self.assertTrue(any(words[:3] == ["sudo", "-n", "unshare"] for words in self.calls))

    def test_owned_preload_success_and_cancellation_clean_only_the_probe_server(self):
        self.server["netns_inode"] = 100
        for cancelled in (False, True):
            with self.subTest(cancelled=cancelled):
                self.calls.clear()
                self.stopped.reset_mock()
                records = []
                def execute(words, seconds=5, data=None, cwd=None):
                    self.calls.append(words)
                    if "server_pid" in words:
                        self.write_pidfile(Path(cwd))
                        return {**OK, "process": {**self.client, "netns_inode": 100}}, b"42\n"
                    if "build" in words:
                        records.append(observation.probe_server(Path(cwd), 42, {**self.client, "netns_inode": 100}, 100))
                        if cancelled:
                            raise observation.CaptureCancelled(15)
                        return OK, b""
                    return UNSUPPORTED, b""
                self.command.side_effect = execute
                if cancelled:
                    with self.assertRaises(observation.CaptureCancelled):
                        observation.namespace_facts()
                else:
                    result = observation.namespace_facts()
                    self.assertEqual(result["preload_server_cleanup"], "exited")
                    self.assertTrue(any(words[:3] == ["sudo", "-n", "unshare"] for words in self.calls))
                self.stopped.assert_called_once_with(records[0])
                self.assertFalse(any("shutdown" in words for words in self.calls))

    def test_prepare_keeps_other_real_attempts_after_one_observer_error(self):
        with mock.patch.object(observation, "namespace_facts", side_effect=OSError(1, MARKER)) as namespace, mock.patch.object(observation, "docker_facts", return_value=observation.fact("partial")) as docker, mock.patch.object(observation, "runner_facts", return_value=observation.fact("partial")) as runner:
            self.assertEqual(observation.prepare(SimpleNamespace(out=str(self.out))), 0)
            namespace.assert_called_once()
            docker.assert_called_once()
            runner.assert_called_once()
        self.assertEqual(self.safe("namespace.json")["coverage"], "error")
        self.assertNotIn(MARKER, json.dumps(self.safe("namespace.json")))
        self.assertEqual(self.safe("docker.json")["coverage"], "partial")


class ObserverControls(TemporaryControl):
    def network_result(self):
        return observation.fact("partial", events=[], socket_samples=[], missed_processes=0,
                                sample_errors=0, samples=0, event_attempt={"decoder_errors": 0})

    def test_ready_pipe_drains_multiple_chunks_and_keeps_exited_kernel_events(self):
        event = b"E connect 23 900 100 1 4 127.0.0.1 4222\n"
        result = self.network_result()
        trace = SimpleNamespace(stdout=mock.Mock())
        chunks = [b"READY\n", event * 128, event * 128, BlockingIOError()]
        with mock.patch.object(observation.os, "read", side_effect=chunks) as reads, mock.patch.object(observation, "incarnation", side_effect=FileNotFoundError()):
            self.assertEqual(observation.drain_events(trace, b"", result), b"")
        self.assertEqual(reads.call_count, 4)
        self.assertTrue(result["event_attempt"]["attached"])
        self.assertEqual(len(result["events"]), 256)
        self.assertEqual(result["missed_processes"], 256)
        for row in result["events"]:
            self.assertEqual((row["pid"], row["start_boot_ns"]), (23, 100))
            self.assertIsNone(row["process"])
            self.assertEqual(row["process_lookup"], "exited-before-decode")

    def test_reused_pid_is_never_attached_to_kernel_event(self):
        result = self.network_result()
        trace = SimpleNamespace(stdout=mock.Mock())
        line = b"E sendto 23 900 100 1 4 192.0.2.1 53\n"
        with mock.patch.object(observation.os, "read", side_effect=[line, b""]), mock.patch.object(observation, "incarnation", return_value={"pid": 23, "start_ticks": 999}):
            observation.drain_events(trace, b"", result)
        self.assertEqual(len(result["events"]), 1)
        self.assertIsNone(result["events"][0]["process"])
        self.assertEqual(result["events"][0]["process_lookup"], "incarnation-changed")
        self.assertEqual(result["events"][0]["start_boot_ns"], 100)
        self.assertTrue(result["event_attempt"]["eof"])

    def test_event_bound_terminates_with_typed_reason_and_never_overfills(self):
        result = self.network_result()
        trace = SimpleNamespace(stdout=mock.Mock())
        line = b"E connect 23 900 100 1 4 127.0.0.1 4222\n"
        with mock.patch.object(observation, "MAX_EVENTS", 2), mock.patch.object(observation.os, "read", return_value=line * 3), mock.patch.object(observation, "incarnation", side_effect=FileNotFoundError()):
            with self.assertRaisesRegex(observation.ObservationLimit, "^event-limit$"):
                observation.drain_events(trace, b"", result)
        self.assertEqual(len(result["events"]), 2)
        self.assertGreater(result["event_attempt"]["unprocessed_batch_bytes"], 0)

    def test_vanished_or_reused_descendant_does_not_skip_later_process(self):
        rows = [{"pid": 41, "start_ticks": 8}, {"pid": 42, "start_ticks": 9}]
        connection = {"inode": 1, "family": "ipv4", "unspecified": False, "remote_address": "192.0.2.1", "remote_port": 443}
        for failure in (FileNotFoundError(), ValueError("descendant-incarnation-changed")):
            with self.subTest(failure=type(failure).__name__):
                result = self.network_result()
                known = {}
                with mock.patch.object(observation, "descendants", return_value=rows), mock.patch.object(observation, "process_fact", side_effect=[failure, rows[1]]), mock.patch.object(observation, "sockets", return_value=[connection]) as sockets, mock.patch.object(observation, "same", return_value=True):
                    observation.sample_sockets(40, known, set(), result, observation.time.monotonic())
                self.assertEqual(result["socket_samples"][0]["process"]["pid"], 42)
                self.assertEqual(result["samples"], 1)
                self.assertEqual(sockets.call_args.args[0], 42)
                self.assertFalse(sockets.call_args.kwargs["include_unix"])
                self.assertEqual(result["missed_processes"] + result["sample_errors"], 1)

    def test_socket_sample_bound_is_not_swallowed_as_a_process_race(self):
        rows = [{"pid": 42, "start_ticks": 9}]
        connections = [{"inode": inode, "family": "ipv4", "unspecified": False} for inode in (1, 2)]
        result = self.network_result()
        with mock.patch.object(observation, "MAX_SAMPLES", 1), mock.patch.object(observation, "descendants", return_value=rows), mock.patch.object(observation, "process_fact", return_value=rows[0]), mock.patch.object(observation, "sockets", return_value=connections), mock.patch.object(observation, "same", return_value=True):
            with self.assertRaisesRegex(observation.ObservationLimit, "^socket-sample-limit$"):
                observation.sample_sockets(40, {}, set(), result, observation.time.monotonic())
        self.assertEqual(len(result["socket_samples"]), 1)

    def run_observer(self, sample_error, cleanup_error=None, iterations=12):
        clock, handlers, chunks = [0.0], {}, [b"READY\n"]
        trace = mock.Mock(pid=55, returncode=None)
        trace.poll.return_value = None

        def sleep(seconds):
            clock[0] += seconds
            if clock[0] >= (iterations - 0.5) * observation.INTERVAL:
                handlers[observation.signal.SIGTERM](observation.signal.SIGTERM, None)

        def read_pipe(*_):
            if chunks:
                return chunks.pop(0)
            raise BlockingIOError()

        def register(number, handler):
            handlers[number] = handler

        with mock.patch.object(observation.time, "monotonic", side_effect=lambda: clock[0]), mock.patch.object(observation.time, "sleep", side_effect=sleep), mock.patch.object(observation.signal, "signal", side_effect=register), mock.patch.object(observation, "same", return_value=True), mock.patch.object(observation, "process_fact", return_value={"pid": 42, "start_ticks": 9}), mock.patch.object(observation, "descendants", return_value=[]), mock.patch.object(observation, "ancestry", return_value=[]), mock.patch.object(observation.subprocess, "Popen", return_value=trace), mock.patch.object(observation, "incarnation", return_value={"pid": 55, "parent": os.getpid(), "start_ticks": 10}), mock.patch.object(observation.os, "set_blocking"), mock.patch.object(observation.os, "read", side_effect=read_pipe), mock.patch.object(observation, "sample_sockets", side_effect=sample_error), mock.patch.object(observation, "stop_process", side_effect=cleanup_error, return_value={"coverage": "complete"}) as stopped, mock.patch.object(Path, "touch") as ready, mock.patch.object(observation.diag, "save", wraps=observation.diag.save) as saved:
            self.assertEqual(observation.observe(SimpleNamespace(out=str(self.out), server="42:9")), 0)
        return self.safe("network.json"), stopped, ready, saved, trace

    def test_failed_samples_save_on_iterations_and_publish_readiness_once(self):
        result, stopped, ready, saved, trace = self.run_observer(FileNotFoundError())
        self.assertEqual(result["iterations"], 12)
        self.assertEqual(result["samples"], 0)
        self.assertEqual(result["sample_errors"], 12)
        self.assertEqual(saved.call_count, 2)
        ready.assert_called_once_with(exist_ok=True)
        stopped.assert_called_once()
        trace.stdout.close.assert_called_once()
        self.assertEqual(result["termination_reason"], "observer-signal")
        self.assertEqual(result["observer_signal"], 15)

    def test_cleanup_permission_error_still_writes_final_network_snapshot(self):
        result, stopped, ready, saved, trace = self.run_observer(FileNotFoundError(), PermissionError(1, MARKER), iterations=1)
        self.assertEqual(result["iterations"], 1)
        self.assertEqual(saved.call_count, 1)
        self.assertEqual(result["event_attempt"]["cleanup"]["coverage"], "error")
        self.assertEqual(result["event_attempt"]["cleanup_error"]["errno"], 1)
        self.assertEqual(result["termination_reason"], "observer-signal")
        self.assertNotIn(MARKER, json.dumps(result))
        self.assertNotIn("native_exit_status", result)
        trace.stdout.close.assert_called_once()

    def test_observer_limit_persists_typed_termination_and_cleanup(self):
        result, stopped, ready, saved, trace = self.run_observer(observation.ObservationLimit("process-limit"))
        self.assertEqual(result["termination_reason"], "process-limit")
        self.assertEqual(result["iterations"], 1)
        self.assertEqual(saved.call_count, 1)
        stopped.assert_called_once()


class ExportControls(TemporaryControl):
    def test_finalization_preserves_status_and_excludes_private_out(self):
        private = {"phase": "terminal", "command_status": 0, "established": True, "expected_incarnation": "23:42", "observed_incarnation": "23:42", "started_ns": "100", "ended_ns": "200", "argv": [MARKER], "environment": {"PRIVATE": MARKER}, "diagnostic": MARKER}
        (self.out / "ownership/server-terminal.json").write_text(json.dumps(private))
        (self.out / "native-invocation.json").write_text(MARKER)
        (self.out / "bep.json").write_text(MARKER)
        (self.out / "ownership/test-client.identity").write_text("99 1234\n")
        for status in (0, 1, 7, 130, 137, 143):
            with self.subTest(status=status), mock.patch.object(observation, "runner_facts", return_value=observation.fact("partial")), mock.patch.object(observation, "native_cases", return_value=observation.fact("partial", cases=[])):
                (self.out / "ownership/native-bazel.exit").write_text(str(status))
                self.assertEqual(observation.finalize(SimpleNamespace(out=str(self.out), status=status, cleanup_status=1)), 0)
                summary = self.safe("summary.json")
                self.assertEqual(summary["hook_exit_status"], status)
                self.assertEqual(summary["native_bazel_exit_status"], status)
                self.assertEqual(summary["native_client"], {"pid": 99, "start_ticks": 1234})
                self.assertEqual(summary["cleanup_status"], 1)
                self.assertIsNone(summary["ownership_verdict"])
                self.assertTrue(summary["proves_no_check"])
                self.assertNotIn(MARKER, json.dumps(summary))
        for path in observation.safe_dir().iterdir():
            self.assertNotIn(MARKER, path.read_text())
            self.assertNotEqual(path.name, "bep.json")

    def test_double_finalize_keeps_both_cursor_batches_and_first_only_events(self):
        batches = [
            observation.fact("partial", cursor_phase="hook-finalization", diagnostic_events=[{"event": "worker-cancellation-or-shutdown"}], diagnostic_limits=[{"role": "worker", "incomplete_tail_bytes": 4}]),
            observation.fact("partial", cursor_phase="host-finalization", diagnostic_events=[{"event": "process-cancellation-finished"}], diagnostic_limits=[{"role": "worker", "incomplete_tail_bytes": 0}]),
        ]
        with mock.patch.object(observation, "runner_facts", side_effect=batches) as runner, mock.patch.object(observation, "native_cases", return_value=observation.fact("partial", cases=[])):
            observation.finalize(SimpleNamespace(out=str(self.out), status=143, cleanup_status=1))
            first = self.safe("runner-after-hook.json")
            observation.finalize(SimpleNamespace(out=str(self.out), status=None, cleanup_status=None))
        self.assertEqual(self.safe("runner-after-hook.json"), first)
        self.assertEqual(first["diagnostic_events"], [{"event": "worker-cancellation-or-shutdown"}])
        self.assertEqual(self.safe("runner-after-host.json"), batches[1])
        self.assertEqual(runner.call_args_list, [mock.call(self.out, "hook-finalization"), mock.call(self.out, "host-finalization")])
        summary = self.safe("summary.json")
        self.assertEqual(summary["fact_kinds"]["runner-after-hook"], "partial")
        self.assertEqual(summary["fact_kinds"]["runner-after-host"], "partial")
        self.assertEqual(summary["hook_exit_status"], 143)
        self.assertEqual(summary["cleanup_status"], 1)
        self.assertIsNone(summary["native_bazel_exit_status"])

    def test_missing_native_exit_keeps_cancellation_and_prebuild_status_distinct(self):
        for status in (7, 130, 143):
            with self.subTest(status=status), mock.patch.object(observation, "runner_facts", return_value=observation.fact("partial")), mock.patch.object(observation, "native_cases", return_value=observation.fact("partial", cases=[])):
                observation.finalize(SimpleNamespace(out=str(self.out), status=status, cleanup_status=1))
                observation.finalize(SimpleNamespace(out=str(self.out), status=None, cleanup_status=None))
                summary = self.safe("summary.json")
                self.assertEqual(summary["hook_exit_status"], status)
                self.assertEqual(summary["cleanup_status"], 1)
                self.assertIsNone(summary["native_bazel_exit_status"])

    def test_host_finalize_preserves_previously_observed_native_exit_if_file_disappears(self):
        exit_file = self.out / "ownership/native-bazel.exit"
        with mock.patch.object(observation, "runner_facts", return_value=observation.fact("partial")), mock.patch.object(observation, "native_cases", return_value=observation.fact("partial", cases=[])):
            exit_file.write_text("1\n")
            observation.finalize(SimpleNamespace(out=str(self.out), status=143, cleanup_status=1))
            exit_file.unlink()
            observation.finalize(SimpleNamespace(out=str(self.out), status=None, cleanup_status=None))
        summary = self.safe("summary.json")
        self.assertEqual(summary["native_bazel_exit_status"], 1)
        self.assertEqual(summary["hook_exit_status"], 143)

    def test_real_diagnostic_cursor_keeps_first_batch_without_relabeling_it(self):
        logs = self.root / "diagnostics"
        logs.mkdir()
        stamp = observation.diag.utc()
        suffix = stamp.replace("-", "").replace(":", "").replace("T", "-").removesuffix("Z")
        runner = logs / ("Runner_" + suffix + "-utc.log")
        worker = logs / ("Worker_" + suffix + "-utc.log")
        line_stamp = stamp.replace("T", " ")
        runner.write_text(f"[{line_stamp} INFO JobDispatcher] Successfully renew job synthetic\n")
        worker.write_text(f"[{line_stamp} INFO Worker] Cancellation/Shutdown message received.\n")
        context = (logs, observation.time.time() - 1, "23:42")
        with mock.patch.object(observation.diag, "worker_context", return_value=context), mock.patch.object(observation, "ancestry", return_value=[]), mock.patch.object(observation, "command", return_value=(UNSUPPORTED, b"")), mock.patch.object(observation, "native_cases", return_value=observation.fact("partial", cases=[])):
            observation.finalize(SimpleNamespace(out=str(self.out), status=143, cleanup_status=1))
            first = self.safe("runner-after-hook.json")
            with worker.open("a") as stream:
                stream.write(f"[{line_stamp} INFO ProcessInvokerWrapper] Process Cancellation finished.\n")
            observation.finalize(SimpleNamespace(out=str(self.out), status=None, cleanup_status=None))
        self.assertEqual(self.safe("runner-after-hook.json"), first)
        self.assertEqual([row["event"] for row in first["diagnostic_events"]], ["lease-renewal-success", "worker-cancellation-or-shutdown"])
        self.assertEqual([row["event"] for row in self.safe("runner-after-host.json")["diagnostic_events"]], ["process-cancellation-finished"])
        self.assertEqual(first["cursor_phase"], "hook-finalization")
        self.assertEqual(self.safe("runner-after-host.json")["cursor_phase"], "host-finalization")

    def test_native_report_binding_does_not_follow_symlink(self):
        state = self.root / "pi-ownership-diagnostic-pi-envoy-pi-envoy-1"
        state.mkdir()
        execution = self.root / "execution"
        execution.mkdir()
        report_root = execution / "declared"
        report_root.mkdir()
        (report_root / "bun").symlink_to(self.root, target_is_directory=True)
        query = self.root / "query.json"
        query.write_text("{}")
        digest = hashlib.sha256(query.read_bytes()).hexdigest()
        (state / "native.json").write_text(json.dumps({"aquery": str(query), "aquery_sha256": digest, "execution_root": str(execution), "label": observation.LABEL}))
        actions = [{"action": 1, "outputs": {"test.outputs": {"path": "declared"}}}]
        with mock.patch.object(observation.diag, "declared_actions", return_value=actions):
            row = observation.native_cases(self.out)
        self.assertEqual(row["cases"], [])
        self.assertEqual(row["coverage"], "partial")
        self.assertTrue(row["reasons"])


if __name__ == "__main__":
    unittest.main()

"""Unprivileged controls: no Docker, systemd, namespace, ptrace or network operation.

The lifecycle stand-ins exercise the real supervisor methods, not a second state
machine. The routing controls evaluate the actual workflow expressions and run
only its scope shell, with source-owned synthetic event values.
"""
import copy
import errno
import importlib.util
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

sys.dont_write_bytecode = True
import yaml

import pi_netns_protocol as protocol
from workflow_expressions import Evaluator, interpolate, runs

HERE = Path(__file__).absolute().parent
ROOT = HERE.parent.parent
SPEC = importlib.util.spec_from_file_location("pi_netns_supervisor", HERE / "pi-netns-prototype.py")
supervisor = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(supervisor)


def authority():
    group = {"startup_flags": [], "flags": protocol.CONTROLS.copy(), "command": "test", "execution": "bazel", "count": 1}
    plan = {"namespace_prototype": {"prototype_only": True, "ownership_proven": False, "ref": protocol.REF},
            "scope": "namespace-prototype", "event": "workflow_dispatch", "selection_complete": True,
            "outputs": {"planner_failed": "false", "namespace_prototype": "true"},
            "entries": [{"selected": True, "entry": "pi-envoy-1", "groups": [group]}]}
    words = ["test", "--config=ci", *protocol.CONTROLS, "--nozip_undeclared_test_outputs",
             "--build_event_json_file=/private/bep.json", "--nobuild_event_json_file_path_conversion",
             "--execution_log_compact_file=/private/execution-log.binpb.zst", "--target_pattern_file=/private/targets"]
    selection = {"selected": True, "labels": [protocol.LABEL]}
    return plan, words, selection


def canary():
    return {"Id": "1" * 64, "Name": "/owned", "Created": "fixture", "Image": "sha256:source",
            "Mounts": [], "Config": {"Image": "source@sha256:pin", "Entrypoint": ["python3"],
                "Cmd": ["-c", "import time; time.sleep(120)"], "Env": ["PUBLIC=value"], "User": "0:0",
                "Labels": {"org.legion.namespace-prototype": "canary"}},
            "HostConfig": {"NetworkMode": "bridge", "NanoCpus": 250000000, "Memory": 134217728,
                "ReadonlyRootfs": True, "PidsLimit": 32, "Privileged": False, "CapDrop": ["ALL"],
                "SecurityOpt": ["no-new-privileges"]}}


class ParserControls(unittest.TestCase):
    def test_exact_ordered_native_command(self):
        plan, words, selected = authority()
        self.assertIs(protocol.native_command(words, plan, selected), plan["entries"][0]["groups"][0])
        for change in (lambda x: x + ["--test_filter=one"], lambda x: ["build", *x[1:]],
                       lambda x: [x[0], x[2], x[1], *x[3:]], lambda x: x[:-1],
                       lambda x: [*x[:3], "--cache_test_results", *x[4:]]):
            with self.subTest(change=change), self.assertRaises(protocol.Unsupported):
                protocol.native_command(change(words.copy()), plan, selected)

    def test_missing_or_changed_authority(self):
        for field, value in (("namespace_prototype", None), ("selection_complete", False),
                             ("event", "pull_request"), ("scope", "other")):
            plan, words, selected = authority()
            plan[field] = value
            with self.subTest(field=field), self.assertRaises(protocol.Unsupported):
                protocol.native_command(words, plan, selected)
        plan, words, selected = authority()
        for labels in ([], [protocol.LABEL, "//other:test"], ["//other:test"]):
            with self.subTest(labels=labels), self.assertRaises(protocol.Unsupported):
                protocol.native_command(words, plan, dict(selected, labels=labels))

    def test_baseline_and_rejection_are_both_required(self):
        before = {"family": 4, "outcome": "connected", "errno": 0}
        for code in protocol.REJECT_ERRNOS:
            self.assertTrue(protocol.control_pass(before, {"family": 4, "outcome": "rejected", "errno": code}))
        for bad in ({"family": 4, "outcome": "unknown", "errno": errno.ETIMEDOUT},
                    {"family": 4, "outcome": "rejected", "errno": None},
                    {"family": 6, "outcome": "rejected", "errno": errno.ENETUNREACH},
                    {"family": 4, "outcome": "connected", "errno": 0}):
            self.assertFalse(protocol.control_pass(before, bad))
        self.assertFalse(protocol.control_pass({"family": 4, "outcome": "rejected", "errno": errno.ENETUNREACH},
                                              {"family": 4, "outcome": "rejected", "errno": errno.ENETUNREACH}))

    def test_private_routes_and_both_default_routes(self):
        subnets = ["172.17.0.0/16", "fd12::/64"]
        protocol.check_routes([{"dst": "127.0.0.0/8"}, {"dst": "::1"}, {"dst": "172.17.0.0/16"},
                               {"dst": "fd12::/64"}], subnets)
        for routes in ([{"dst": "default"}], [{}], [{"dst": "0.0.0.0/0"}],
                       [{"dst": "::/0"}], [{"dst": "1.1.1.1/32"}], [{"dst": "10.0.0.0/8"}]):
            with self.subTest(routes=routes), self.assertRaises(protocol.Unsupported):
                protocol.check_routes(routes, subnets)
        with self.assertRaises(protocol.Unsupported):
            protocol.check_routes([], ["8.8.8.0/24"])
        protocol.check_routes([{"dst": "ff00::/8", "type": "multicast", "dev": "lo"},
                               {"dst": "fe80::/64", "dev": "docker0"}], subnets)
        for route in ({"dst": "ff00::/8", "type": "multicast", "dev": "eth0"},
                      {"dst": "ff00::/8", "dev": "docker0"}, {"dst": "fe80::/64", "dev": "eth0"}):
            with self.assertRaises(protocol.Unsupported):
                protocol.check_routes([route], subnets)

    def test_only_bridge_peers_are_interfaces(self):
        links = [{"ifindex": 1, "ifname": "lo"}, {"ifindex": 2, "ifname": "docker0"},
                 {"ifindex": 3, "ifname": "veth1", "master": "docker0", "linkinfo": {"info_kind": "veth"}}]
        protocol.check_links(links, "docker0")
        for extra in ({"ifindex": 4, "ifname": "eth0"},
                      {"ifindex": 4, "ifname": "veth2", "master": "outside", "linkinfo": {"info_kind": "veth"}}):
            with self.assertRaises(protocol.Unsupported):
                protocol.check_links([*links, extra], "docker0")

    def test_explicit_family_rules_allow_all_127_not_all_private_ranges(self):
        for family in (4, 6):
            rules = protocol.firewall_rules(family, "docker0", ["172.17.0.0/16", "fd12::/64"])
            self.assertEqual(rules["OUTPUT"][0], ["-o", "lo", "-d", "127.0.0.0/8" if family == 4 else "::1/128", "-j", "ACCEPT"])
            for chain in rules.values():
                self.assertEqual(chain[-1][0:2], ["-j", "REJECT"])
                self.assertNotIn("0.0.0.0/0", json.dumps(chain))
                self.assertNotIn("::/0", json.dumps(chain))
            self.assertNotIn("10.0.0.0/8", json.dumps(rules))

    def test_canary_cleanup_requires_full_identity_not_label(self):
        image_args = ("source@sha256:pin", "sha256:source", ["PUBLIC=value"], "bridge", "owned")
        self.assertEqual(len(protocol.canary_identity(canary(), *image_args)), 64)
        for path, value in ((["Image"], "substitute"), (["Name"], "/other"), (["Mounts"], ["mount"]),
                            (["Config", "User"], "1000:1000"), (["Config", "Env"], ["SECRET=value"]),
                            (["Config", "Cmd"], ["other"]), (["HostConfig", "NetworkMode"], "host"),
                            (["HostConfig", "Memory"], 1), (["HostConfig", "Privileged"], True),
                            (["HostConfig", "CapAdd"], ["NET_ADMIN"])):
            row = canary()
            target = row
            for part in path[:-1]:
                target = target[part]
            target[path[-1]] = value
            with self.subTest(path=path), self.assertRaises(protocol.Unsupported):
                protocol.canary_identity(row, *image_args)

    def test_lifecycle_requires_actual_nats_processes_and_full_stop(self):
        rows, observed = [], {}
        for pid, mode, fixture in ((21, "core", None), (22, "jetstream", "legion-nats-test-fixture")):
            base = {"label": protocol.LABEL, "service": "nats", "pid": pid, "start_ticks": "100", "incarnation": f"{pid}:100",
                    "sha256": "1" * 64, "state_root": "/private", "mode": mode,
                    "client": "127.0.0.1:5000", "monitor": "127.0.0.1:5001"}
            if fixture:
                base["fixture"] = fixture
            rows.extend([dict(base, part="launch", readiness="pending"), dict(base, part="healthy", readiness="passed"),
                         dict(base, part="stop", readiness="passed", exit_code=0, wrapper_exit_code=0)])
            observed[(pid, 100)] = {"netns": 44, "exe_sha256": "1" * 64}
        self.assertEqual(len(protocol.lifecycle_rows(rows, observed, 44)), 2)
        for changed_rows, changed_observed in ((rows[:-1], observed), (rows, {}), (rows, {(21, 100): {"netns": 45, "exe_sha256": "1" * 64}})):
            with self.assertRaises(protocol.Unsupported):
                protocol.lifecycle_rows(changed_rows, changed_observed, 44)
        changed = copy.deepcopy(rows)
        changed[-1]["exit_code"] = 1
        with self.assertRaises(protocol.Unsupported):
            protocol.lifecycle_rows(changed, observed, 44)


    def test_original_environment_keeps_kernel_bytes_not_python_locale_changes(self):
        raw = b"A=value\0EMPTY=\0BYTES=\xff\0"
        with mock.patch.object(Path, "read_bytes", return_value=raw), \
                mock.patch.dict(os.environ, {"LC_CTYPE": "coerced-by-interpreter"}):
            result = supervisor.original_environment()
        self.assertEqual(result["A"], "value")
        self.assertEqual(result["EMPTY"], "")
        self.assertEqual(os.fsencode(result["BYTES"]), b"\xff")
        self.assertNotIn("LC_CTYPE", result)

    def test_duplicate_original_environment_is_refused_not_collapsed(self):
        with mock.patch.object(Path, "read_bytes", return_value=b"A=first\0A=second\0"):
            with self.assertRaises(protocol.Unsupported):
                supervisor.original_environment()


    def test_original_stopped_objects_are_preserved_without_publishing_config(self):
        p = supervisor.Prototype.__new__(supervisor.Prototype)
        row = canary()
        row["State"] = {"Status": "exited", "Running": False, "Restarting": False}
        row["HostConfig"]["RestartPolicy"] = {"Name": "no"}
        row["NetworkSettings"] = {"Networks": {}}
        p.docker = mock.Mock(side_effect=lambda *args: row["Id"] if args[0] == "ps" else "")
        p.document = mock.Mock(return_value=[row])
        result = p.objects()
        self.assertEqual(result["containers"], [row["Id"]])
        self.assertEqual(len(result["container_config"][row["Id"]]), 64)
        self.assertNotIn("PUBLIC", json.dumps(result))
        row["State"]["Running"] = True
        with self.assertRaises(protocol.Unsupported):
            p.objects()
        row["State"]["Running"] = False
        row["HostConfig"]["RestartPolicy"]["Name"] = "always"
        with self.assertRaises(protocol.Unsupported):
            p.objects()

    def test_pi_report_does_not_claim_nonroot_browser_coverage(self):
        context = {"uid": 1000, "gid": 1000, "groups": [1000], "env": {}, "cwd": "/original",
                   "argv": [], "bazel": "/declared/bazel"}
        with mock.patch.object(supervisor.json, "load", return_value=context), \
                mock.patch.object(supervisor.os, "geteuid", return_value=0), \
                mock.patch.object(Path, "stat", return_value=mock.Mock(st_uid=1000, st_mode=0o40700)), \
                mock.patch.object(supervisor.signal, "signal"):
            p = supervisor.Prototype("/private")
        self.assertTrue(p.report["prototype_only"])
        self.assertFalse(p.report["ownership_proven"])
        self.assertEqual(p.report["browser_container_confinement"], {
            "observed": False, "uid": 1001, "ipc_init_mounts": "unchanged-browser-contract-not-exercised",
            "coverage": "unproved-by-pi-only-execution"})


class PIDControls(unittest.TestCase):
    def test_pidfd_is_opened_before_incarnation_check(self):
        order = []
        expected = {"pid": 22, "parent": 10, "start_ticks": 100, "netns": 44}
        with mock.patch.object(protocol.os, "pidfd_open", side_effect=lambda *a: order.append("open") or 8), \
                mock.patch.object(protocol, "process", side_effect=lambda *a: order.append("identity") or expected), \
                mock.patch.object(protocol, "live", return_value=True), mock.patch.object(protocol.os, "close"):
            held = protocol.HeldProcess(22, expected)
            held.close()
        self.assertEqual(order, ["open", "identity"])

    def test_reused_pid_or_changed_namespace_gets_no_signal(self):
        held = protocol.HeldProcess.__new__(protocol.HeldProcess)
        held.fd = 8
        held.identity = {"pid": 22, "parent": 10, "start_ticks": 100, "netns": 44}
        for change in ({"start_ticks": 101}, {"netns": 45}):
            with mock.patch.object(protocol, "live", return_value=True), \
                    mock.patch.object(protocol, "process", return_value=held.identity | change), \
                    mock.patch.object(protocol.signal, "pidfd_send_signal") as send:
                with self.assertRaises(protocol.Unsupported):
                    held.signal(signal.SIGTERM)
                send.assert_not_called()

    def test_reparenting_does_not_lose_proven_descendant(self):
        held = protocol.HeldProcess.__new__(protocol.HeldProcess)
        held.fd = 8
        held.identity = {"pid": 22, "parent": 10, "start_ticks": 100, "netns": 44}
        with mock.patch.object(protocol, "live", return_value=True), \
                mock.patch.object(protocol, "process", return_value=held.identity | {"parent": 1}), \
                mock.patch.object(protocol.signal, "pidfd_send_signal") as send:
            held.signal(signal.SIGTERM)
            send.assert_called_once_with(8, signal.SIGTERM, None, 0)

    def test_closed_descriptor_stop_is_idempotent(self):
        held = protocol.HeldProcess.__new__(protocol.HeldProcess)
        held.fd = None
        held.signal = mock.Mock()
        held.stop()
        held.stop()
        held.signal.assert_not_called()

    def test_namespace_descriptor_and_original_env_reach_every_command(self):
        p = supervisor.Prototype.__new__(supervisor.Prototype)
        p.cancelled, p.restoring, p.nsfd = None, False, 17
        p.root, p.env, p.enter = Path("/original/cwd"), {"ORIGINAL": "unchanged"}, mock.Mock()
        command = mock.Mock(returncode=0)
        command.communicate.return_value = (b"done", b"")
        command.poll.return_value = 0
        with mock.patch.object(supervisor.subprocess, "Popen", return_value=command) as popen:
            self.assertEqual(p.run(["original-bazel", "info"], user=True), (0, b"done"))
            options = popen.call_args.kwargs
            self.assertEqual(options["pass_fds"], (17,))
            self.assertIs(options["env"], p.env)
            self.assertEqual(options["cwd"], p.root)
            options["preexec_fn"]()
            p.enter.assert_called_once_with(True)

    def test_enter_changes_only_network_then_restores_exact_credentials(self):
        p = supervisor.Prototype.__new__(supervisor.Prototype)
        p.nsfd, p.uid, p.gid, p.groups = 17, 1001, 1002, [1002, 1003]
        calls = []
        with mock.patch.object(supervisor, "syscall", side_effect=lambda *a: calls.append(a)), \
                mock.patch.object(supervisor.os, "close", side_effect=lambda *a: calls.append(("close", *a))), \
                mock.patch.object(supervisor.os, "setgroups", side_effect=lambda *a: calls.append(("groups", *a))), \
                mock.patch.object(supervisor.os, "setgid", side_effect=lambda *a: calls.append(("gid", *a))), \
                mock.patch.object(supervisor.os, "setuid", side_effect=lambda *a: calls.append(("uid", *a))):
            p.enter(True)
        self.assertEqual(calls, [("setns", 17, supervisor.CLONE_NEWNET), ("close", 17),
                                 ("groups", [1002, 1003]), ("gid", 1002), ("uid", 1001)])

    def test_direct_python_transport_preserves_argv_environment_and_cwd(self):
        words = ["test", "--ordered=two words", "", "literal*$value"]
        environment = {"PATH": os.environ["PATH"], "SHLVL": "7", "_": "original-native-command",
                       "LC_ALL": "C", "ORIGINAL": "unchanged"}
        program = ("import json,os,sys; "
                   "print(json.dumps({'argv':sys.argv[1:], 'cwd':os.getcwd(), "
                   "'env':dict(os.fsdecode(v).split('=',1) for v in "
                   "open('/proc/self/environ','rb').read().split(b'\\0') if v)}))")
        reader, writer = os.pipe()
        try:
            os.write(writer, b"go")
            os.close(writer)
            writer = None
            done = subprocess.run([str(HERE / "pi-netns-prototype.py"), "--exec-gated", str(reader),
                                   sys.executable, "-c", program, *words],
                                  pass_fds=(reader,), env=environment, cwd=ROOT, capture_output=True)
        finally:
            os.close(reader)
            if writer is not None:
                os.close(writer)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(json.loads(done.stdout), {"argv": words, "cwd": str(ROOT), "env": environment})

    def test_unacknowledged_transport_never_executes_native_command(self):
        reader, writer = os.pipe()
        try:
            os.write(writer, b"no")
            os.close(writer)
            writer = None
            done = subprocess.run([str(HERE / "pi-netns-prototype.py"), "--exec-gated", str(reader),
                                   sys.executable, "-c", "print('unexpected-native-execution')"],
                                  pass_fds=(reader,), cwd=ROOT, capture_output=True)
        finally:
            os.close(reader)
            if writer is not None:
                os.close(writer)
        self.assertEqual(done.returncode, 2, done.stderr)
        self.assertEqual(done.stdout, b"")


class LifecycleControls(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory(dir=os.environ.get("TEST_TMPDIR") or os.environ.get("TMPDIR"))
        self.addCleanup(self.temporary.cleanup)
        self.calls = []
        self.p = supervisor.Prototype.__new__(supervisor.Prototype)
        p = self.p
        p.directory = Path(self.temporary.name)
        p.restored, p.restoring, p.mutated = False, False, True
        p.bazel, p.bazel_private_started, p.nsfd = "original-bazel", True, 15
        p.namespace, p.keeper_pipe, p.keeper_pid = 44, 14, 900
        p.keeper = mock.Mock()
        p.keeper.close.side_effect = lambda: self.calls.append("keeper-close")
        child, p.server = mock.Mock(), mock.Mock()
        child.stop.side_effect = lambda: self.calls.append("test-stop")
        p.server.stop.side_effect = lambda: self.calls.append("server-stop")
        p.owned = {10: child, 11: p.server}
        p.canaries, p.canary_intents, p.dropins, p.created_dirs = {}, {}, [], []
        p.image, p.image_was_present, p.services_restored = None, True, False
        p.before = {"services": {"docker.service": {"identity": {"netns": 1}, "config": {}, "unit_bytes": "unit", "exe": "exe", "argv": "argv"}},
                    "socket": {"ActiveState": "active"}, "socket_config": "socket", "settings": {},
                    "store": "original-store", "objects": {}, "images": {}, "host": {}}
        p.runner_before = [{"netns": 1}]
        p.runner = lambda: p.runner_before
        p.snapshot = lambda: copy.deepcopy(p.before)
        p.system = lambda *args: self.calls.append(args)
        p.run = lambda argv, **kw: self.calls.append(tuple(argv))
        p.fact = lambda kind, **kw: self.calls.append(kind)
        p.save = lambda: None
        p.report = {}

    def perform(self):
        with mock.patch.object(supervisor.os, "write", side_effect=lambda *a: self.calls.append("keeper-release")), \
                mock.patch.object(supervisor.os, "close"), mock.patch.object(supervisor.os, "waitpid"), \
                mock.patch.object(Path, "iterdir", return_value=iter([])):
            self.p.cleanup()

    def test_restore_order_and_idempotent_completion(self):
        self.perform()
        self.assertLess(self.calls.index("test-stop"), self.calls.index(("original-bazel", "shutdown")))
        self.assertLess(self.calls.index(("original-bazel", "shutdown")), self.calls.index(("stop", "docker.socket")))
        self.assertLess(self.calls.index(("stop", "docker.socket")), self.calls.index(("stop", "docker.service")))
        self.assertLess(self.calls.index(("stop", "docker.service")), self.calls.index(("stop", "containerd.service")))
        self.assertLess(self.calls.index(("start", "containerd.service")), self.calls.index(("start", "docker.service")))
        self.assertLess(self.calls.index("exact-restoration"), self.calls.index("keeper-release"))
        self.assertEqual(self.p.report["restoration"], "verified")
        before = self.calls.copy()
        self.p.cleanup()
        self.assertEqual(self.calls, before)

    def test_failed_restore_never_releases_keeper_or_claims_success(self):
        self.p.snapshot = lambda: dict(self.p.before, store="different")
        with self.assertRaises(protocol.Unsupported):
            self.perform()
        self.assertEqual(self.p.report["restoration"], "failed-or-unknown")
        self.assertNotIn("keeper-release", self.calls)
        self.assertNotIn("exact-restoration", self.calls)
        self.assertEqual(self.p.keeper_pipe, 14)
        self.assertEqual(self.p.nsfd, 15)

    def test_originally_inactive_socket_is_restored_inactive(self):
        self.p.before["socket"]["ActiveState"] = "inactive"
        self.perform()
        self.assertEqual(self.calls.count(("stop", "docker.socket")), 2)

    def test_cancellation_still_uses_same_restore_path(self):
        self.p.cancelled = signal.SIGTERM
        self.perform()
        self.assertTrue(self.p.restored)
        self.assertEqual(self.p.cancelled, signal.SIGTERM)

    def test_missing_owned_paths_are_already_removed(self):
        path = self.p.directory / "missing.conf"
        directory = self.p.directory / "missing.d"
        path.write_bytes(b"owned")
        directory.mkdir()
        self.p.dropins = [(path, path.lstat(), protocol.hashed(b"owned"))]
        self.p.created_dirs = [(directory, directory.lstat())]
        path.unlink()
        directory.rmdir()
        self.perform()
        self.assertEqual(self.p.report["restoration"], "verified")

    def test_unchanged_owned_paths_are_removed(self):
        directory = self.p.directory / "owned.d"
        directory.mkdir()
        path = directory / "owned.conf"
        path.write_bytes(b"owned")
        self.p.dropins = [(path, path.lstat(), protocol.hashed(b"owned"))]
        self.p.created_dirs = [(directory, directory.lstat())]
        self.perform()
        self.assertFalse(path.exists())
        self.assertFalse(directory.exists())
        self.assertEqual(self.p.report["restoration"], "verified")

    def test_replaced_dropin_is_retained_and_restoration_fails(self):
        for replacement in ("file", "changed-bytes", "symlink", "dangling-symlink", "directory"):
            with self.subTest(replacement=replacement):
                self.calls.clear()
                path = self.p.directory / (replacement + ".conf")
                path.write_bytes(b"owned")
                self.p.dropins = [(path, path.lstat(), protocol.hashed(b"owned"))]
                if replacement == "changed-bytes":
                    path.write_bytes(b"changed")
                else:
                    path.rename(path.with_suffix(".original"))
                    if replacement == "file":
                        path.write_bytes(b"owned")
                    elif replacement == "directory":
                        path.mkdir()
                    else:
                        target = self.p.directory / (replacement + ".target")
                        if replacement == "symlink":
                            target.write_bytes(b"unrelated")
                        path.symlink_to(target)
                identity = path.lstat()
                with self.assertRaisesRegex(protocol.Unsupported, "restoration-failed"):
                    self.perform()
                self.assertEqual((path.lstat().st_ino, path.lstat().st_mode), (identity.st_ino, identity.st_mode))
                if replacement in ("file", "changed-bytes"):
                    self.assertEqual(path.read_bytes(), b"changed" if replacement == "changed-bytes" else b"owned")
                self.assertEqual(self.p.report["restoration"], "failed-or-unknown")
                self.assertNotIn("keeper-release", self.calls)
                self.assertFalse(self.p.restored)
                if replacement == "symlink":
                    self.assertEqual(target.read_bytes(), b"unrelated")

    def test_replaced_owned_directory_is_retained_and_restoration_fails(self):
        for replacement in ("directory", "file", "symlink", "dangling-symlink"):
            with self.subTest(replacement=replacement):
                self.calls.clear()
                directory = self.p.directory / (replacement + ".d")
                directory.mkdir()
                self.p.created_dirs = [(directory, directory.lstat())]
                directory.rename(directory.with_suffix(".original"))
                if replacement == "directory":
                    directory.mkdir()
                elif replacement == "file":
                    directory.write_bytes(b"unrelated")
                else:
                    target = self.p.directory / (replacement + ".target.d")
                    if replacement == "symlink":
                        target.mkdir()
                        (target / "unrelated").write_bytes(b"unrelated")
                    directory.symlink_to(target, target_is_directory=True)
                identity = directory.lstat()
                with self.assertRaisesRegex(protocol.Unsupported, "restoration-failed"):
                    self.perform()
                self.assertEqual(directory.lstat(), identity)
                self.assertEqual(self.p.report["restoration"], "failed-or-unknown")
                self.assertNotIn("keeper-release", self.calls)
                self.assertFalse(self.p.restored)
                if replacement == "symlink":
                    self.assertEqual((target / "unrelated").read_bytes(), b"unrelated")


class EntryWitnessControls(unittest.TestCase):
    def test_owned_dropin_selects_only_matching_inode_and_keeper_path(self):
        source = (ROOT / "bazel/bun/runner.sh").read_text()
        function = source.split("prototype_namespace_matches() {\n", 1)[1].split("\n}\n", 1)[0]
        # Root-owned fixture creation would require privilege; only that stat result is supplied.
        script = ("prototype_namespace_matches() {\n" + function + "\n}\n"
                  "stat() {\n"
                  "  [ \"$#\" = 4 ] && [ \"$1\" = -c ] && [ \"$2\" = %u ] && [ \"$3\" = -- ] && "
                  "[ \"$4\" = \"$WITNESS_PATH\" ] || return 2\n"
                  "  printf '%s\\n' \"$WITNESS_OWNER\"\n"
                  "}\n"
                  "prototype_namespace_matches \"$1\" \"$2\"\n")
        namespace = Path("/proc/self/ns/net").stat().st_ino
        with tempfile.TemporaryDirectory(dir=os.environ.get("TEST_TMPDIR") or os.environ.get("TMPDIR")) as temporary:
            directory = Path(temporary)
            valid_name = f"90-pi-netns-pi-netns-private-control-net-{namespace}-pid-987654321.conf"
            valid_body = "[Service]\nNetworkNamespacePath=/proc/987654321/ns/net\n"
            cases = [
                (valid_name, valid_body, namespace, "0", True),
                (valid_name, valid_body, namespace + 1, "0", False),
                (valid_name, valid_body, namespace, "1000", False),
                ("90-pi-netns-pi-netns-private-control.conf", valid_body, namespace, "0", False),
                (valid_name, "[Service]\nNetworkNamespacePath=/proc/987654322/ns/net\n", namespace, "0", False),
                (valid_name, "[Service]\nNetworkNamespacePath=/proc/987654321/ns/mnt\n", namespace, "0", False),
                (valid_name, "[Service]\nNetworkNamespacePath=/proc/self/ns/net\n", namespace, "0", False),
                (valid_name, valid_body + "PrivateNetwork=yes\n", namespace, "0", False),
            ]
            for name, body, inode, owner, selected in cases:
                with self.subTest(name=name, body=body, inode=inode, owner=owner):
                    path = directory / name
                    path.write_text(body)
                    done = subprocess.run(["bash", "-euo", "pipefail", "-c", script, "witness", str(path), str(inode)],
                                          env={"PATH": os.environ["PATH"], "WITNESS_OWNER": owner,
                                               "WITNESS_PATH": str(path)},
                                          capture_output=True)
                    self.assertEqual(done.returncode, 0 if selected else 1, done.stderr)
                    self.assertEqual(done.stdout, b"")


class NativeEvidenceControls(unittest.TestCase):
    def test_relative_bun_case_identities_keep_all_outcomes_and_duplicates(self):
        with tempfile.TemporaryDirectory(dir=os.environ.get("TEST_TMPDIR") or os.environ.get("TMPDIR")) as temporary:
            directory = Path(temporary)
            p = supervisor.Prototype.__new__(supervisor.Prototype)
            p.out, p.namespace, p.uid, p.gid, p.groups = directory, 44, 1000, 1000, [1000]
            p.observed, p.sample_gaps = {}, 0
            facts = {}
            p.fact = lambda kind, **fields: facts.update({kind: fields})
            (directory / "bep.json").write_text(json.dumps({
                "id": {"testResult": {"label": protocol.LABEL, "run": 1, "shard": 1, "attempt": 1}},
                "testResult": {"cachedLocally": False, "executionInfo": {"cachedRemotely": False},
                               "testActionOutput": [{"name": "test.log", "uri": (directory / "test.log").as_uri()}]},
                "lastMessage": True}) + "\n")
            (directory / "netns-test-entry.json").write_text(json.dumps({
                "prototype_only": True, "ownership_proven": False, "pid": 22, "start_ticks": 100,
                "netns": 44, "uid": 1000, "gid": 1000, "groups": [1000],
                "argv_sha256": "1" * 64, "env_sha256": "2" * 64, "cwd_sha256": "3" * 64}))
            (directory / "test.xml").write_text("""<?xml version="1.0" encoding="UTF-8"?>
<testsuites name="bun test" tests="6">
  <testsuite name="extensions/example.test.ts" file="extensions/example.test.ts">
    <testsuite name="outer" file="extensions/example.test.ts">
      <testcase name="repeated" file="extensions/example.test.ts" line="10" time="0.1" />
      <testcase name="fails" file="extensions/example.test.ts" line="20" time="0.2"><failure /></testcase>
      <testcase name="skips" file="extensions/example.test.ts" line="30" time="0"><skipped /></testcase>
      <testcase name="later" file="extensions/example.test.ts" line="40" time="0"><skipped message="TODO" /></testcase>
      <testcase name="repeated" file="extensions/example.test.ts" line="10" time="0.3" />
      <testcase name="(unnamed)" file="extensions/example.test.ts" time="0"><failure /></testcase>
    </testsuite>
  </testsuite>
</testsuites>
""")
            with mock.patch.object(supervisor, "lifecycle_rows", return_value=[]):
                p.native_evidence()
            record = facts["native-cases"]
            self.assertEqual([record[k] for k in ("count", "passed", "failed", "skipped", "todo", "hook_failures")],
                             [5, 2, 1, 1, 1, 1])
            expected = [("outer > repeated", 10, "pass", 0.1), ("outer > fails", 20, "fail", 0.2),
                        ("outer > skips", 30, "skip", 0.0), ("outer > later", 40, "todo", 0.0),
                        ("outer > repeated", 10, "pass", 0.3)]
            self.assertEqual(record["cases"], [
                {"ordinal": ordinal, "case_sha256": protocol.hashed(["packages/pi-envoy/extensions/example.test.ts", name, line]),
                 "status": status, "seconds": seconds}
                for ordinal, (name, line, status, seconds) in enumerate(expected)])
            (directory / "test.xml").write_text("<testsuites tests='1'></testsuites>")
            with mock.patch.object(supervisor, "lifecycle_rows", return_value=[]):
                with self.assertRaisesRegex(protocol.Unsupported, "missing-native-cases"):
                    p.native_evidence()


class RoutingControls(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.workflow = yaml.safe_load((ROOT / ".github/workflows/ci.yaml").read_text())

    def context(self, mode, result="success", outputs=None):
        return {"inputs": {"namespace-prototype": mode, "formal-models-deep": False, "every-job": False,
                           "two-builds-previous": "", "migration-base": "", "formal-models-models": "", "round-trips": "default"},
                "github": {"event_name": "workflow_dispatch", "run_attempt": "1", "ref": protocol.REF,
                           "run_id": "123", "sha": "1" * 40, "event": {"pull_request": {"draft": False}}},
                "needs": {"changes": {"result": result, "outputs": outputs or {}}}}

    def test_failed_plan_has_no_native_fallback_in_mode(self):
        for name, job in self.workflow["jobs"].items():
            if "needs.changes.result != 'success'" not in str(job.get("if", "")):
                continue
            with self.subTest(job=name):
                self.assertFalse(runs(job, Evaluator(self.context(True, "failure")), name))
                ordinary = runs(job, Evaluator(self.context(False, "failure")), name)
                self.assertTrue(ordinary)

    def test_only_original_pi_selector_admits_prototype(self):
        for name, job in self.workflow["jobs"].items():
            if "uses" not in job or "needs.changes.outputs." not in str(job.get("if", "")):
                continue
            context = self.context(True, outputs={"pi_envoy": "true"})
            with self.subTest(job=name):
                self.assertEqual(runs(job, Evaluator(context), name), name == "pi-envoy")

    def test_default_native_outputs_are_false_only_in_mode(self):
        for mode in (False, True):
            context = self.context(mode)
            context["steps"] = {"scope": {"outputs": {}}}
            for name in ("test", "envoy_go", "envoy_go_race_docs"):
                self.assertEqual(interpolate(self.workflow["jobs"]["changes"]["outputs"][name], Evaluator(context)),
                                 "false" if mode else "true")

    def test_scope_shell_exact_ref_and_conflicts(self):
        step = next(s for s in self.workflow["jobs"]["changes"]["steps"] if s.get("id") == "scope")
        with tempfile.TemporaryDirectory(dir=os.environ.get("TEST_TMPDIR") or os.environ.get("TMPDIR")) as directory:
            output = Path(directory) / "outputs"
            base = {"PATH": os.environ["PATH"], "GITHUB_OUTPUT": str(output), "GITHUB_EVENT_NAME": "workflow_dispatch",
                    "GITHUB_REF": protocol.REF, "IS_MAIN": "false", "NAMESPACE_PROTOTYPE_MODE": "true", "EVERY_JOB": "false",
                    "TWO_BUILDS_PREVIOUS": "", "FORMAL_MODELS_DEEP": "false", "MIGRATION_BASE": "",
                    "FORMAL_MODELS_MODELS": "", "ROUND_TRIPS": "default"}
            cases = [({}, True), ({"GITHUB_REF": protocol.REF.upper()}, False), ({"GITHUB_REF": "refs/heads/main"}, False),
                     ({"GITHUB_EVENT_NAME": "pull_request"}, False), ({"EVERY_JOB": "true"}, False),
                     ({"TWO_BUILDS_PREVIOUS": "previous"}, False), ({"FORMAL_MODELS_DEEP": "true"}, False),
                     ({"MIGRATION_BASE": "commit"}, False), ({"FORMAL_MODELS_MODELS": "model"}, False),
                     ({"ROUND_TRIPS": "plain"}, False), ({"NAMESPACE_PROTOTYPE_MODE": "false"}, True)]
            for change, passes in cases:
                with self.subTest(change=change):
                    output.unlink(missing_ok=True)
                    done = subprocess.run(["bash", "-e", "-c", step["run"]], env=base | change, cwd=ROOT, capture_output=True)
                    self.assertEqual(done.returncode == 0, passes, done.stderr)
                    if not passes:
                        self.assertFalse(output.exists(), "refusal published scope outputs")


if __name__ == "__main__":
    unittest.main()

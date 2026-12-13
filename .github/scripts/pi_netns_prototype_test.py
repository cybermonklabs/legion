"""Unprivileged controls: no Docker, systemd, namespace, ptrace or network operation.

The lifecycle stand-ins exercise the real supervisor methods, not a second state
machine. The routing controls evaluate the actual workflow expressions and run
only its scope shell, with source-owned synthetic event values.
"""
import copy
import errno
import hashlib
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


class ConfiguredInputControls(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory(dir=os.environ.get("TEST_TMPDIR") or os.environ.get("TMPDIR"))
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)
        self.graph = {
            "artifacts": [], "pathFragments": [],
            "targets": [{"id": 1, "label": protocol.LABEL, "ruleClassId": 1},
                        {"id": 2, "label": protocol.LABEL + "_inner", "ruleClassId": 2}],
            "ruleClasses": [{"id": 1, "name": "service_test"}, {"id": 2, "name": "sh_test"}],
            "configuration": [{"id": 1, "mnemonic": "k8-fastbuild", "checksum": "target"},
                              {"id": 2, "mnemonic": "k8-opt-exec", "checksum": "tool", "isTool": True}],
            "actions": [
                {"targetId": 1, "configurationId": 1, "mnemonic": "TestRunner", "inputDepSetIds": [1]},
                {"targetId": 1, "configurationId": 1, "mnemonic": "Middleman",
                 "inputDepSetIds": [4], "outputIds": [1]},
                {"targetId": 1, "configurationId": 1, "mnemonic": "SymlinkTree",
                 "inputDepSetIds": [5], "outputIds": [4], "primaryOutputId": 4},
                {"targetId": 1, "configurationId": 1, "mnemonic": "SourceSymlinkManifest",
                 "inputDepSetIds": [6], "outputIds": [10], "primaryOutputId": 10},
                {"targetId": 2, "configurationId": 1, "mnemonic": "TestRunner", "inputDepSetIds": [7]},
                {"targetId": 1, "configurationId": 2, "mnemonic": "TestRunner", "inputDepSetIds": [7]},
                {"targetId": 2, "configurationId": 1, "mnemonic": "GoCompilePkg", "outputIds": [9]},
                {"targetId": 2, "configurationId": 1, "mnemonic": "UnresolvedSymlink",
                 "outputIds": [12], "unresolvedSymlinkTarget": "../absent-target"}],
            "depSetOfFiles": [
                {"id": 1, "transitiveDepSetIds": [2, 3], "directArtifactIds": [3]},
                {"id": 2, "directArtifactIds": [1, 2]},
                {"id": 3, "transitiveDepSetIds": [2], "directArtifactIds": [2]},
                {"id": 4, "directArtifactIds": [4, 5, 6, 7, 8, 11, 12, 13]},
                {"id": 5, "directArtifactIds": [10]},
                {"id": 6, "directArtifactIds": [12]},
                {"id": 7, "directArtifactIds": [9]}]}
        for number, name, tree in (
                (1, "virtual-with-no-filename-convention", False),
                (2, "test-setup", False), (3, "xml-generator", False),
                (4, "public-runfiles/MANIFEST", False), (5, "public-executable", False),
                (6, "data/source", False), (7, "generated/tree", True),
                (8, "generated/empty-tree", True), (9, "unused-transitive-output", False),
                (10, "source-map", False), (11, "repo-map", False),
                (12, "generated/link", False), (13, "overridden-not-a-spawn-input", False)):
            parts, parent = name.split("/"), None
            for part in parts:
                fragment = {"id": len(self.graph["pathFragments"]) + 1, "label": part}
                if parent is not None:
                    fragment["parentId"] = parent
                self.graph["pathFragments"].append(fragment)
                parent = fragment["id"]
            artifact = {"id": number, "pathFragmentId": parent}
            if tree:
                artifact["isTreeArtifact"] = True
            self.graph["artifacts"].append(artifact)
        for name, content in (("test-setup", b"setup"), ("xml-generator", b"xml"),
                              ("public-executable", b"exe"), ("data/source", b"data"),
                              ("generated/tree/deep/child", b"tree"), ("repo-map", b"repo")):
            path = self.root / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(content)
        (self.root / "generated/empty-tree").mkdir()
        (self.root / "generated/link").symlink_to("../absent-target")
        (self.root / "public-runfiles").mkdir()
        self.manifest = self.root / "public-runfiles/MANIFEST"
        self.manifest.write_text(
            "_main/executable " + str(self.root / "public-executable") + "\n"
            "_main/custom/data " + str(self.root / "data/source") + "\n"
            "_main/tree " + str(self.root / "generated/tree") + "\n"
            "_main/empty-tree " + str(self.root / "generated/empty-tree") + "\n"
            "_main/empty-file \n"
            "_main/link ../absent-target\n"
            "_repo_mapping " + str(self.root / "repo-map") + "\n")
        self.manifest.rename(self.root / "source-map")
        self.manifest.symlink_to("../source-map")
        self.graph["actions"][3]["fileContents"] = self.manifest.read_bytes().decode("latin-1")

    def set_manifest(self, content):
        self.manifest.write_bytes(content)
        self.graph["actions"][3]["fileContents"] = content.decode("latin-1")

    def collect(self):
        self.report = {}
        return supervisor.preload_files(self.graph, self.root, self.report)

    def test_public_spawn_expands_shared_dag_and_virtual_middleman_not_unused_outputs(self):
        result = self.collect()
        self.assertEqual(result["actions"], 1)
        self.assertEqual(result["files"], 6)
        self.assertEqual(result["bytes"], 23)
        self.assertEqual(result["empty_files"], 1)
        self.assertEqual(result["symlinks"], 1)
        self.assertEqual(result["runfiles_trees"], 1)
        self.assertEqual(result["manifests"], 1)
        self.assertFalse((self.root / "virtual-with-no-filename-convention").exists())
        (self.root / "unused-transitive-output").write_bytes(b"unused compile bytes")
        (self.root / "overridden-not-a-spawn-input").write_bytes(b"overridden runfile bytes")
        self.assertEqual(self.collect(), result)
        (self.root / "test-setup").write_bytes(b"changed direct runtime input")
        self.assertNotEqual(self.collect()["declared_bytes_sha256"], result["declared_bytes_sha256"])

    def test_tree_child_and_manifest_mapping_both_bind_the_input_digest(self):
        before = self.collect()
        (self.root / "generated/tree/deep/child").write_bytes(b"changed tree bytes")
        after = self.collect()
        self.assertNotEqual(before["declared_bytes_sha256"], after["declared_bytes_sha256"])
        self.set_manifest(self.manifest.read_bytes().replace(b"_main/custom/data ", b"custom-root/data "))
        moved = self.collect()
        self.assertEqual(moved["files"], after["files"])
        self.assertEqual(moved["bytes"], after["bytes"])
        self.assertNotEqual(moved["declared_bytes_sha256"], after["declared_bytes_sha256"])

    def test_manifest_escapes_keep_spaces_newlines_backslashes_and_nonascii_bytes(self):
        source = self.root / "target with space\nand\\slash-\N{SNOWMAN}"
        source.write_bytes(b"escaped")
        target = str(source).replace("\\", "\\b").replace("\n", "\\n")
        self.set_manifest(self.manifest.read_bytes() +
                          (" _main/path\\swith\\nnewline\\band-slash " + target + "\n").encode())
        result = self.collect()
        self.assertEqual((result["files"], result["bytes"]), (7, 30))
        source.unlink()
        with self.assertRaises(FileNotFoundError) as raised:
            self.collect()
        self.assertEqual(raised.exception.filename, str(source))
        self.assertNotIn(str(source), json.dumps(self.report))

    def test_missing_declared_bytes_fail_without_reading_an_unused_transitive_output(self):
        missing = self.root / "data/source"
        missing.unlink()
        with self.assertRaises(FileNotFoundError) as raised:
            self.collect()
        self.assertEqual(raised.exception.filename, str(missing))
        self.assertEqual(self.report["failed_input"], {
            "operation": "file-hash", "resource": "declared-test-input",
            "path_sha256": hashlib.sha256(os.fsencode(missing)).hexdigest(), "errno": errno.ENOENT})
        self.assertFalse((self.root / "unused-transitive-output").exists())
        self.assertNotIn(str(missing), json.dumps(self.report))

    def test_missing_manifest_is_a_failure_not_an_empty_runfiles_tree(self):
        self.manifest.unlink()
        with self.assertRaises(FileNotFoundError) as raised:
            self.collect()
        self.assertEqual(raised.exception.filename, str(self.manifest))
        self.assertEqual(self.report["failed_input"]["resource"], "runfiles-manifest")

    def test_ordinary_file_and_directory_links_hash_reachable_bytes(self):
        path = self.root / "data/source"
        path.unlink()
        path.symlink_to("../public-executable")
        (self.root / "generated/tree/alias").symlink_to("deep", target_is_directory=True)
        result = self.collect()
        self.assertEqual((result["files"], result["bytes"]), (7, 26))
        path.unlink()
        path.symlink_to("../not-materialized")
        with self.assertRaises(FileNotFoundError):
            self.collect()

    def test_unresolved_symlink_hashes_link_text_without_inventing_target_bytes(self):
        before = self.collect()
        path = self.root / "generated/link"
        self.assertFalse(path.exists())
        path.unlink()
        path.symlink_to("../different-absent-target")
        with self.assertRaises(protocol.Unsupported):
            self.collect()
        self.graph["actions"][-1]["unresolvedSymlinkTarget"] = "../different-absent-target"
        self.set_manifest(self.manifest.read_bytes().replace(b"../absent-target", b"../different-absent-target"))
        after = self.collect()
        self.assertNotEqual(before["declared_bytes_sha256"], after["declared_bytes_sha256"])
        self.assertEqual(before["bytes"], after["bytes"])

    def test_empty_direct_tree_is_kept_but_empty_runfiles_tree_has_no_file_input(self):
        self.graph["depSetOfFiles"][0]["directArtifactIds"].append(8)
        result = self.collect()
        self.assertEqual(result["empty_directories"], 1)
        self.assertEqual((result["files"], result["bytes"]), (6, 23))
        (self.root / "generated/empty-tree").rmdir()
        with self.assertRaises(FileNotFoundError):
            self.collect()

    def test_missing_producer_does_not_turn_a_virtual_input_into_an_empty_file(self):
        self.graph["actions"].pop(1)
        with self.assertRaises(FileNotFoundError):
            self.collect()

    def test_broken_reference_cycles_and_ambiguous_configuration_refuse(self):
        variants = []
        missing = copy.deepcopy(self.graph)
        missing["depSetOfFiles"][1]["directArtifactIds"].append(999)
        variants.append(missing)
        cycle = copy.deepcopy(self.graph)
        cycle["depSetOfFiles"][1]["transitiveDepSetIds"] = [1]
        variants.append(cycle)
        cycle = copy.deepcopy(self.graph)
        cycle["pathFragments"][0]["parentId"] = cycle["pathFragments"][0]["id"]
        variants.append(cycle)
        configured = copy.deepcopy(self.graph)
        configured["configuration"].append({"id": 3, "checksum": "other-target"})
        configured["actions"].append(dict(configured["actions"][0], configurationId=3))
        variants.append(configured)
        for graph in variants:
            with self.subTest(graph=graph), self.assertRaises(protocol.Unsupported):
                supervisor.preload_files(graph, self.root, {})

    def test_exact_checksum_selects_one_configuration_without_merging_its_inputs(self):
        before = self.collect()
        self.graph["configuration"].append({"id": 3, "checksum": "native-test"})
        self.graph["actions"].append({
            "targetId": 1, "configurationId": 3, "mnemonic": "TestRunner", "inputDepSetIds": [7]})
        self.assertEqual(supervisor.preload_files(
            self.graph, self.root, {}, configuration_checksum="target"), before)
        with self.assertRaises(FileNotFoundError) as raised:
            supervisor.preload_files(self.graph, self.root, {}, configuration_checksum="native-test")
        self.assertEqual(raised.exception.filename, str(self.root / "unused-transitive-output"))
        with self.assertRaises(protocol.Unsupported):
            supervisor.preload_files(self.graph, self.root, {}, configuration_checksum="not-an-analyzed-configuration")

    def test_matching_disk_manifests_cannot_replace_the_configured_declaration(self):
        self.manifest.write_bytes(b"changed-mapping " + os.fsencode(self.root / "data/source") + b"\n")
        with self.assertRaisesRegex(protocol.Unsupported, "changed-configured-runfiles-declaration"):
            self.collect()

    def test_malformed_mapping_never_becomes_an_empty_or_normalized_input(self):
        for content in (b"missing-separator\n", b"../outside /unused\n", b"/absolute /unused\n",
                        b" _main/bad\\xescape /unused\n", b"_main/empty \n_main/empty \n",
                        b"_main/unterminated "):
            with self.subTest(content=content):
                self.set_manifest(content)
                with self.assertRaises(protocol.Unsupported):
                    self.collect()

    def test_directory_cycle_is_refused_instead_of_omitting_input_bytes(self):
        (self.root / "generated/tree/deep/back").symlink_to("..", target_is_directory=True)
        with self.assertRaises(protocol.Unsupported):
            self.collect()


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
        p.events = []

        def fact(kind, **fields):
            self.calls.append(kind)
            p.events.append({"kind": kind, **fields})

        p.fact = fact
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
        self.assertEqual(self.p.report["keeper_release"], "released-last")
        before = self.calls.copy()
        self.p.cleanup()
        self.assertEqual(self.calls, before)

    def test_failed_restore_never_releases_keeper_or_claims_success(self):
        self.p.snapshot = lambda: dict(self.p.before, store="different")
        with self.assertRaises(protocol.Unsupported):
            self.perform()
        self.assertEqual(self.p.report["restoration"], "failed-or-unknown")
        self.assertEqual(self.p.report["keeper_release"], "retained-restoration-unproven")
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

    def without_keeper(self):
        p = self.p
        p.mutated, p.bazel_private_started = False, False
        p.nsfd = p.keeper_pipe = p.keeper_pid = p.keeper = None
        p.owned = {}

    def preload_input(self, resource):
        p = self.p
        p.root, p.env, p.words = p.directory, {"GITHUB_OUTPUT": "original-output"}, authority()[1]
        expected = {"images": {"judge": "source@sha256:" + "1" * 64}, "settings": {}}
        image = {"Id": "sha256:source", "Config": {"Env": ["PUBLIC=value"]}}
        graph = {"artifacts": [{"id": 1, "pathFragmentId": 1}],
                 "pathFragments": [{"id": 1, "label": "private-" + resource}],
                 "targets": [{"id": 1, "label": protocol.LABEL}],
                 "configuration": [{"id": 1, "checksum": "target"}],
                 "actions": [{"targetId": 1, "configurationId": 1, "mnemonic": "TestRunner",
                              "inputDepSetIds": [1]}],
                 "depSetOfFiles": [{"id": 1, "directArtifactIds": [1]}]}
        p.document = mock.Mock(side_effect=[expected, [image], graph])
        p.images = lambda: {image["Id"]: "image-hash"}
        missing = p.directory / ("judge-inputs" if resource == "judge-inputs" else "private-" + resource)
        missing.write_bytes(b"owned")
        missing.unlink()

        def run(argv, **kw):
            if argv == ["bash", str(supervisor.HERE / "pi-legion-runtime-inputs.sh")]:
                self.assertEqual(p.env["GITHUB_OUTPUT"], str(p.directory / "judge-inputs"))
                if resource != "judge-inputs":
                    (p.directory / "judge-inputs").write_text(
                        "images=" + json.dumps(expected["images"]) + "\nsettings={}\n")
            return 0, b""

        p.run = run
        p.text = mock.Mock(return_value=str(p.directory))
        return missing

    def test_missing_preload_bytes_reraise_original_with_hashed_input(self):
        missing = self.preload_input("declared-output")
        original, seen = supervisor.file_hash, []

        def read(path):
            try:
                return original(path)
            except OSError as error:
                seen.append(error)
                raise

        with mock.patch.object(supervisor, "file_hash", side_effect=read):
            with self.assertRaises(FileNotFoundError) as raised:
                self.p.preload()
        self.assertIs(raised.exception, seen[0])
        self.assertEqual(raised.exception.filename, str(missing))
        self.assertEqual(self.p.report["failed_input"], {
            "operation": "file-hash", "resource": "declared-test-input",
            "path_sha256": hashlib.sha256(os.fsencode(missing)).hexdigest(), "errno": errno.ENOENT})
        self.assertEqual(self.p.env["GITHUB_OUTPUT"], "original-output")
        self.assertNotIn("preloaded", self.calls)
        self.assertNotIn(str(missing), json.dumps(self.p.report))
        self.assertNotIn(missing.name, json.dumps(self.p.report))

    def test_primary_missing_input_survives_separate_cleanup_error(self):
        self.without_keeper()
        missing = self.preload_input("declared-output")
        self.p.cancelled = None
        self.p.preflight = lambda: None
        self.p.snapshot = lambda: dict(self.p.before, store="changed-private-store")
        self.p.out = self.p.directory / "published"
        self.p.out.mkdir()
        self.p.uid, self.p.gid = os.getuid(), os.getgid()
        self.p.save = supervisor.Prototype.save.__get__(self.p)
        self.assertEqual(self.p.execute(), 2)
        report = json.loads((self.p.out / "namespace-prototype.json").read_text())
        self.assertEqual(report["failure_class"], "FileNotFoundError")
        self.assertEqual(report["failure_site"]["exception_class"], "FileNotFoundError")
        self.assertEqual(report["failure_site"]["errno"], errno.ENOENT)
        self.assertEqual([frame["function"] for frame in report["failure_site"]["frames"]],
                         ["execute", "preload", "preload_files", "walk", "file_hash"])
        self.assertFalse(report["failure_site"]["frames_truncated"])
        self.assertEqual(report["failure_site"]["omitted_own_frames"], 0)
        self.assertEqual(report["failure_state"], {
            "phase": "preload",
            "preload_operations": {"image-helper": "completed", "root-build": "completed",
                                   "configured-input-query": "completed", "input-hash": "started"},
            "services_transition_started": False, "keeper_forked": False,
            "private_bazel_start_attempted": False})
        self.assertEqual(report["cleanup_failures"][0]["exception_class"], "Unsupported")
        self.assertIsNone(report["cleanup_failures"][0]["errno"])
        self.assertEqual([frame["function"] for frame in report["cleanup_failures"][0]["frames"]],
                         ["attempt", "verify", "require"])
        self.assertEqual(report["cleanup_failure"]["exception_class"], "Unsupported")
        self.assertEqual(report["disposition"], "restoration-failed")
        self.assertEqual(report["restoration"], "failed-or-unknown")
        self.assertEqual(report["keeper_release"], "not-created")
        self.assertIn(str(missing), (self.p.directory / "failure").read_text())
        self.assertIn("existing-state-not-restored", (self.p.directory / "restoration-diagnostics").read_text())
        for private in (str(missing), missing.name, "No such file", "changed-private-store",
                        "existing-state-not-restored", str(self.p.directory)):
            self.assertNotIn(private, json.dumps(report))

    def test_missing_judge_inputs_retains_preload_site_without_file_hash_site(self):
        self.without_keeper()
        missing = self.preload_input("judge-inputs")
        self.p.cancelled, self.p.before = None, None
        self.p.preflight = lambda: None
        self.assertEqual(self.p.execute(), 2)
        site = self.p.report["failure_site"]
        self.assertEqual((site["exception_class"], site["errno"]), ("FileNotFoundError", errno.ENOENT))
        self.assertEqual([frame["function"] for frame in site["frames"]], ["execute", "preload"])
        self.assertEqual(self.p.report["failure_state"]["phase"], "preload")
        self.assertEqual(self.p.report["failure_state"]["preload_operations"], {"image-helper": "started"})
        self.assertNotIn("failed_input", self.p.report)
        self.assertNotIn(str(missing), json.dumps(self.p.report))
        self.assertEqual(self.p.env["GITHUB_OUTPUT"], "original-output")
        self.assertEqual(self.p.report["disposition"], "unsupported-or-incomplete")
        self.assertEqual(self.p.report["keeper_release"], "not-created")

    def test_exception_sites_filter_foreign_frames_and_report_truncation(self):
        self.without_keeper()
        self.p.cancelled, self.p.before = None, None
        missing = self.p.directory / "private-missing-bytes"
        missing.write_bytes(b"owned")
        missing.unlink()
        external_path = self.p.directory / "pi-netns-prototype.py"
        external_path.write_text("def invoke(read, path):\n    return read(path)\n")
        spec = importlib.util.spec_from_file_location("private_foreign_module", external_path)
        external = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(external)
        try:
            external.invoke(supervisor.file_hash, missing)
        except FileNotFoundError as error:
            original = error
        trace = original.__traceback__
        while trace.tb_frame.f_code is not supervisor.file_hash.__code__:
            trace = trace.tb_next
        own_line = trace.tb_lineno

        def fail():
            raise original

        self.p.preflight = fail
        for _ in range(10):
            self.assertEqual(self.p.execute(), 2)
        site = self.p.report["failure_site"]
        self.assertEqual((site["exception_class"], site["errno"]), ("FileNotFoundError", errno.ENOENT))
        self.assertEqual(len(site["frames"]), 8)
        self.assertTrue(site["frames_truncated"])
        self.assertEqual(site["omitted_own_frames"], 3)
        self.assertEqual(site["frames"][-1], {
            "module": "pi-netns-prototype.py", "function": "file_hash", "line": own_line})
        self.assertTrue(all(set(frame) == {"module", "function", "line"} and
                            frame["module"] == "pi-netns-prototype.py" and
                            frame["function"] in ("execute", "file_hash") and type(frame["line"]) is int
                            for frame in site["frames"]))
        self.assertNotIn(str(missing), json.dumps(site))
        self.assertNotIn("private-missing-bytes", json.dumps(site))
        self.assertNotIn("No such file", json.dumps(site))

    def test_keeper_not_created_is_reported_despite_restoration_failure(self):
        self.without_keeper()
        self.p.snapshot = lambda: dict(self.p.before, store="different")
        with self.assertRaisesRegex(protocol.Unsupported, "restoration-failed"):
            self.p.cleanup()
        self.assertEqual(self.p.report["keeper_release"], "not-created")
        self.assertEqual(self.p.report["restoration"], "failed-or-unknown")
        self.assertFalse(self.p.restored)

    def test_cleanup_oserror_retains_errno_site_and_owned_bytes_privately(self):
        directory = self.p.directory / "private-nonempty-owned-directory"
        directory.mkdir()
        child = directory / "private-retained-bytes"
        child.write_bytes(b"retained")
        self.p.created_dirs = [(directory, directory.lstat())]
        with self.assertRaisesRegex(protocol.Unsupported, "restoration-failed"):
            self.perform()
        site, = self.p.report["cleanup_failures"]
        self.assertEqual((site["exception_class"], site["errno"]), ("OSError", errno.ENOTEMPTY))
        self.assertEqual([frame["function"] for frame in site["frames"]], ["attempt", "remove_directory"])
        self.assertEqual(child.read_bytes(), b"retained")
        self.assertEqual(self.p.report["keeper_release"], "retained-restoration-unproven")
        self.assertEqual(self.p.report["restoration"], "failed-or-unknown")
        self.assertNotIn(str(directory), json.dumps(self.p.report))
        self.assertNotIn(directory.name, json.dumps(self.p.report))
        self.assertNotIn("Directory not empty", json.dumps(self.p.report))

    def test_real_keeper_is_released_after_existing_gate_passes(self):
        self.real_keeper_state(True)

    def test_real_keeper_is_retained_when_service_restoration_is_unproven(self):
        self.real_keeper_state(False)

    def real_keeper_state(self, restored):
        self.without_keeper()
        p = self.p
        reader, writer = os.pipe()
        try:
            child = subprocess.Popen([
                sys.executable, "-c",
                "import os,sys; sys.exit(0 if os.read(int(sys.argv[1]),7)==b'release' else 2)",
                str(reader)], pass_fds=(reader,), stdin=subprocess.DEVNULL,
                stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        except BaseException:
            os.close(writer)
            raise
        finally:
            os.close(reader)
        held = None
        try:
            held = protocol.HeldProcess(child.pid)
            p.keeper, p.keeper_pid, p.keeper_pipe = held, child.pid, writer
            if restored:
                p.before = None
                p.cleanup()
                self.assertEqual(p.report["keeper_release"], "released-last")
                self.assertIsNone(p.keeper_pid)
                self.assertIsNone(p.keeper_pipe)
                self.assertIsNone(held.fd)
            else:
                p.mutated = True
                changed = copy.deepcopy(p.before)
                changed["services"]["docker.service"]["config"] = {"changed": True}
                p.snapshot = lambda: changed
                with self.assertRaisesRegex(protocol.Unsupported, "restoration-failed"):
                    p.cleanup()
                self.assertEqual(p.report["keeper_release"], "retained-restoration-unproven")
                self.assertEqual((p.keeper_pid, p.keeper_pipe), (child.pid, writer))
                self.assertTrue(protocol.live(held.fd))
                self.assertFalse(p.services_restored)
        finally:
            if child.poll() is None:
                child.kill()
            child.wait()
            if p.keeper_pipe is not None:
                os.close(p.keeper_pipe)
                p.keeper_pipe = None
            elif held is None:
                os.close(writer)
            if held is not None:
                held.close()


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

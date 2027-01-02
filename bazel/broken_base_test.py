"""Read change bases that do not load with the pinned Bazel, and name the packages a change touches.

These tests use Bazel's own query results and build events to distinguish a failed package
load from a repository fetch failure.
"""

import contextlib
import json
import os
import re
import runpy
import select
import signal
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

import size_ratchet
from bazel_patterns import QueryFailed, RuleGraph, empty_unloaded, package_probe_flags, touched_packages

DEFS = '''def _pass(ctx):
    pass

fixture_test = rule(implementation = _pass, test = True)
'''
MODULE = '''module(name = "fixture")
bazel_dep(name = "platforms", version = "{platforms}")
single_version_override(module_name = "platforms", version = "{platforms}")
http_archive = use_repo_rule("@bazel_tools//tools/build_defs/repo:http.bzl", "http_archive")
http_archive(name = "gone", sha256 = "{digest}", url = "http://127.0.0.1:9/gone.tar.gz")
'''
LOADS_DEFS = 'load("//:defs.bzl", "fixture_test")\n'
HEALTHY = LOADS_DEFS + 'fixture_test(name = "steady_test")\n'
SELECTOR = runpy.run_path(str(Path(__file__).absolute().parents[1] / ".github/scripts/ci-required.py"))


def git(*args):
    identity = ("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid")
    return subprocess.check_output(["git", *identity, *args], text=True).strip()


def write(files):
    for path, content in files.items():
        Path(path).parent.mkdir(parents=True, exist_ok=True)
        Path(path).write_text(content)


def commit(files):
    write(files)
    git("add", "-A")
    git("commit", "-q", "-m", "fixture")
    return git("rev-parse", "HEAD")


class RepositoryTest(unittest.TestCase):
    def setUp(self):
        self.work = Path(self.enterContext(tempfile.TemporaryDirectory())).resolve()
        repository = self.work / "repository"
        repository.mkdir()
        self.enterContext(contextlib.chdir(repository))
        git("init", "-q")


class BazelRepositoryTest(RepositoryTest):
    @classmethod
    def setUpClass(cls):
        """A registry of the modules that Bazel itself depends on, so that no query downloads one."""
        cls.registry = Path(cls.enterClassContext(tempfile.TemporaryDirectory()))
        (cls.registry / "MODULE.bazel").touch()
        install = subprocess.check_output(
            [os.environ.get("BAZEL", "bazel"), "--batch", "info", "install_base"], cwd=cls.registry, text=True).strip()
        own = Path(install, "embedded_tools/MODULE.bazel").read_text()
        cls.modules = dict(re.findall(r'^bazel_dep\(name = "([^"]+)", version = "([^"]+)"', own, re.M))
        for name, version in cls.modules.items():
            module = cls.registry / "modules" / name / version
            module.mkdir(parents=True)
            (module / "MODULE.bazel").write_text(f'module(name = "{name}", version = "{version}")\n')
            (module / "source.json").write_text(
                f'{{"url": "http://127.0.0.1:9/{name}.tar.gz", "integrity": "sha256-{"A" * 43}="}}')

    def base_with(self, broken):
        return commit({
            ".bazelrc": "startup --host_jvm_args=-XX:TieredStopAtLevel=1\n"
                        f"common --registry=file://{self.registry} --lockfile_mode=off "
                        "--incompatible_autoload_externally= --repository_disable_download\n",
            "MODULE.bazel": MODULE.format(platforms=self.modules["platforms"], digest="0" * 64),
            "BUILD.bazel": "",
            "defs.bzl": DEFS,
            "healthy/BUILD.bazel": HEALTHY,
            "broken/BUILD.bazel": broken,
        })


class ProbeServerCase(BazelRepositoryTest):
    def shared_load_failure(self):
        self.base_with("")
        packages = {f"shared_{index}" for index in range(4)}
        base = commit({
            "hub.bzl": "invalid syntax )\n",
            **{f"{package}/BUILD.bazel": 'load("//:hub.bzl", "fixture_test")\n'
               'fixture_test(name = "shared_test")\n' for package in packages},
        })
        commit({
            "hub.bzl": DEFS,
            "healthy/BUILD.bazel": HEALTHY + 'fixture_test(name = "new_test")\n',
        })
        return base, packages

    def record_probes(self):
        wrapper = self.work / "record-bazel"
        events = self.work / "probe-events.jsonl"
        wrapper.write_text("""#!/usr/bin/env bash
status=0
if [[ ${PROBE_SKIP_SHUTDOWN:-} == 1 && ${!#} == shutdown ]]; then
    exit 0
fi
"$REAL_BAZEL" "$@" || status=$?
for arg in "$@"; do
    case "$arg" in
        --build_event_json_file=*)
            cat "${arg#*=}" >> "$PROBE_EVENTS"
            if [[ -n ${PROBE_READY:-} ]]; then
                printf '%s\\n' "$$" > "$PROBE_READY"
                exec cat
            fi
            ;;
    esac
done
exit "$status"
""")
        wrapper.chmod(0o755)
        return {"BAZEL": str(wrapper), "REAL_BAZEL": os.environ.get("BAZEL", "bazel"), "PROBE_EVENTS": str(events)}

    @staticmethod
    def probe_pids(env):
        records = map(json.loads, Path(env["PROBE_EVENTS"]).read_text().splitlines())
        return [int(record["started"]["serverPid"]) for record in records if "started" in record]


class BaseGraphServerTest(ProbeServerCase):
    def test_a_repeated_argument_leaves_the_rest_of_the_base_readable(self):
        base = self.base_with(
            LOADS_DEFS + 'fixture_test(\n    name = "twice_test",\n    tags = ["a"],\n    tags = ["b"],\n)\n')
        commit({
            "broken/BUILD.bazel": LOADS_DEFS + 'fixture_test(name = "twice_test", tags = ["a"])\n',
            "healthy/BUILD.bazel": HEALTHY + 'fixture_test(name = "new_test")\n',
        })
        graph = size_ratchet.base_graph(base, self.work)
        self.assertEqual(graph.tests(), ["//healthy:steady_test"])
        self.assertEqual(graph.unloaded, {"//broken"})

    def test_shared_load_failure_reuses_the_probe_server(self):
        base, packages = self.shared_load_failure()
        env = self.record_probes()
        with mock.patch.dict(os.environ, env):
            graph = size_ratchet.base_graph(base, self.work)
        self.assertEqual(graph.unloaded, {f"//{package}" for package in packages})
        self.assertEqual(graph.tests(), ["//healthy:steady_test"])
        probe_pids = self.probe_pids(env)
        self.assertGreaterEqual(len(probe_pids), len(packages))
        self.assertEqual(len(set(probe_pids)), 1, probe_pids)

    def test_term_during_cleanup_still_reaps_the_probe_server(self):
        output = self.work / "probe-output"
        server = output / "server"
        server.mkdir(parents=True)
        process = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(30)", f"--output_base={output}"])
        pid_file = server / "server.pid.txt"
        pid_file.write_text(str(process.pid))
        original = Path.read_text
        sent = False

        def signal_on_pid_read(path, *args, **kwargs):
            nonlocal sent
            if path == pid_file and not sent:
                sent = True
                os.kill(os.getpid(), signal.SIGTERM)
            return original(path, *args, **kwargs)

        try:
            with mock.patch.dict(os.environ, {"BAZEL": "/bin/true"}), mock.patch.object(
                Path, "read_text", signal_on_pid_read
            ):
                with self.assertRaises(SystemExit) as rejected:
                    with package_probe_flags(("--batch", f"--output_base={output}"), 2):
                        pass
            self.assertTrue(sent)
            self.assertEqual(rejected.exception.code, 128 + signal.SIGTERM)
            self.assertEqual(process.wait(timeout=5), -signal.SIGKILL)
        finally:
            if process.poll() is None:
                process.kill()
                process.wait()


class ProbeServerStopTest(ProbeServerCase):
    def test_successful_shutdown_that_leaves_a_server_running_fails_recovery(self):
        base, _ = self.shared_load_failure()
        tested = Path.cwd()
        base_tree = self.work / "base"
        git("worktree", "add", "--quiet", "--detach", str(base_tree), base)
        env = self.record_probes()
        output = f"--output_base={self.work / 'probe-output'}"
        with contextlib.chdir(base_tree), mock.patch.dict(os.environ, env | {"PROBE_SKIP_SHUTDOWN": "1"}):
            try:
                with self.assertRaises(subprocess.CalledProcessError) as rejected:
                    empty_unloaded(tested, ("--batch", output))
                self.assertEqual(rejected.exception.returncode, 75)
                pids = set(self.probe_pids(env))
                self.assertEqual(len(pids), 1)
                for pid in pids:
                    state = subprocess.run(["ps", "-o", "stat=", "-p", str(pid)], text=True,
                                           capture_output=True).stdout.strip()
                    self.assertTrue(not state or state.startswith("Z"), f"Bazel server {pid} survived: {state}")
                self.assertEqual(git("status", "--porcelain"), "")
            finally:
                subprocess.run([env["REAL_BAZEL"], output, "--nobatch", "shutdown"],
                               stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=15)

    def test_term_stops_the_probe_server_before_leaving_the_base(self):
        self.assert_term_stops_probe_server(("--batch",))

    def test_term_stops_the_inventory_probe_server(self):
        self.assert_term_stops_probe_server(())

    def assert_term_stops_probe_server(self, startup_flags):
        base, _ = self.shared_load_failure()
        tested = Path.cwd()
        base_tree = self.work / "base"
        git("worktree", "add", "--quiet", "--detach", str(base_tree), base)
        env = self.record_probes()
        output = f"--output_base={self.work / 'probe-output'}"
        ready_pipe = self.work / "ready"
        os.mkfifo(ready_pipe)
        ready = os.open(ready_pipe, os.O_RDWR | os.O_NONBLOCK)
        self.addCleanup(os.close, ready)
        helper = Path(__file__).resolve().with_name("bazel_patterns.py")
        process = subprocess.Popen(
            [sys.executable, str(helper), "empty-unloaded", str(tested), *startup_flags, output],
            cwd=base_tree, env=os.environ | env | {"PROBE_READY": str(ready_pipe)},
            stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
        )
        try:
            self.assertTrue(select.select([ready], [], [], 30)[0], "Bazel did not reach the probe")
            client_pid = int(os.read(ready, 32))
            [server_pid] = self.probe_pids(env)
            os.kill(client_pid, 0)
            os.kill(server_pid, 0)
            process.terminate()
            process.wait(timeout=15)
            for pid in (client_pid, server_pid):
                state = subprocess.run(["ps", "-o", "stat=", "-p", str(pid)], text=True,
                                       capture_output=True).stdout.strip()
                self.assertTrue(not state or state.startswith("Z"), f"Bazel process {pid} was still running: {state}")
            stdout, stderr = process.communicate()
            self.assertIn(process.returncode, (-signal.SIGTERM, 128 + signal.SIGTERM), stderr)
            self.assertEqual(stdout, b"")
            self.assertEqual(git("-C", str(base_tree), "status", "--porcelain"), "")
        finally:
            if process.poll() is None:
                process.kill()
                process.wait()
            process.communicate()
            server_flags = ("--nobatch", "--max_idle_secs=60") if startup_flags else ()
            subprocess.run([env["REAL_BAZEL"], output, *server_flags, "shutdown"],
                           cwd=base_tree, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=15)


class BaseGraphTest(BazelRepositoryTest):
    def test_a_repository_that_was_not_fetched_leaves_the_base_unread(self):
        base = self.base_with('load("@gone//:defs.bzl", "gone")\n')
        commit({"broken/BUILD.bazel": ""})
        with self.assertRaises(ValueError) as raised:
            size_ratchet.base_graph(base, self.work)
        self.assertIn(base, str(raised.exception))
        self.assertIn("gone", str(raised.exception))

    def test_a_fetch_failure_aborts_the_probe_before_any_package_is_emptied(self):
        duplicate = LOADS_DEFS + 'fixture_test(name = "twice_test", tags = ["a"], tags = ["b"])\n'
        self.base_with(duplicate)
        base = commit({"missing_dep/BUILD.bazel": 'load("@gone//:defs.bzl", "gone")\n'})
        commit({"broken/BUILD.bazel": LOADS_DEFS, "missing_dep/BUILD.bazel": ""})
        tested = Path.cwd()
        base_tree = self.work / "base"
        git("worktree", "add", "--quiet", "--detach", str(base_tree), base)
        with contextlib.chdir(base_tree):
            with self.assertRaises(QueryFailed) as raised:
                empty_unloaded(tested, ("--batch", f"--output_base={self.work / 'probe-output'}"))
            self.assertIn("gone", raised.exception.stderr)
            self.assertEqual(Path("broken/BUILD.bazel").read_text(), duplicate)
            self.assertEqual(git("status", "--porcelain"), "")
        self.assertEqual(git("status", "--porcelain"), "")

    def test_an_unrelated_broken_package_leaves_the_base_unread(self):
        duplicate = LOADS_DEFS + 'fixture_test(name = "twice_test", tags = ["a"], tags = ["b"])\n'
        self.base_with(duplicate)
        base = commit({"unrelated/BUILD.bazel": duplicate})
        commit({"broken/BUILD.bazel": LOADS_DEFS + 'fixture_test(name = "twice_test", tags = ["a"])\n'})
        with self.assertRaises(ValueError) as raised:
            size_ratchet.base_graph(base, self.work)
        self.assertIn(base, str(raised.exception))
        self.assertIn("unrelated", str(raised.exception))


class RequiredSelectorCase(BazelRepositoryTest):
    @staticmethod
    def selector_files():
        source = Path(__file__).absolute().parents[1]
        files = (".github/scripts/ci-required.py", ".github/scripts/ci-comparison.sh",
                 "bazel/bazel_patterns.py", "bazel/ratchet_moves.py", "bazel/size_ratchet.py")
        return {name: (source / name).read_text() for name in files} | {
            "BUILD.bazel": LOADS_DEFS + f'fixture_test(name = "{SELECTOR["GAZELLE_TEST"][3:]}", size = "small")\n',
        }

    def select(self, base, head, **env):
        trusted = self.work / "trusted"
        if not trusted.exists():
            git("worktree", "add", "--quiet", "--detach", str(trusted), base)
        inherited = {name: value for name, value in os.environ.items() if name != "LEGION_REQUIRED_RECOVERY_FILE"}
        result = subprocess.run([sys.executable, "-I", str(trusted / ".github/scripts/ci-required.py"),
                                 base, head, "required"], env=inherited | {"GITHUB_WORKSPACE": str(trusted)} | env,
                                text=True, capture_output=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(git("-C", str(trusted), "status", "--porcelain"), "")
        return result.stdout.splitlines()

    def assert_required_recovery(self, base, head, labels):
        marker = self.work / "required-recovery"
        selected = self.select(base, head, LEGION_REQUIRED_RECOVERY_FILE=str(marker))
        self.assertEqual(selected, sorted({*labels, *SELECTOR["ALWAYS_REQUIRED"]}))
        self.assertEqual(marker.read_text(), f"{base} {head}\n")


class RequiredSelectorTest(RequiredSelectorCase):
    def test_required_selector_includes_restored_tests_and_their_dependents(self):
        duplicate = LOADS_DEFS + 'fixture_test(name = "twice_test", size = "small", tags = ["a"], tags = ["b"])\n'
        self.base_with(duplicate)
        base = commit({
            **self.selector_files(),
            "defs.bzl": DEFS.replace("test = True", 'test = True, attrs = {"inputs": attr.label_list(allow_files = True)}'),
            "dependent/BUILD.bazel": LOADS_DEFS
            + 'fixture_test(name = "consumer_test", size = "small", inputs = ["//broken:payload"])\n',
            "broken/payload": "",
        })
        head = commit({"broken/BUILD.bazel": LOADS_DEFS
                       + 'exports_files(["payload"])\nfixture_test(name = "twice_test", size = "small")\n'})
        self.assert_required_recovery(
            base, head, [SELECTOR["GAZELLE_TEST"], "//broken:twice_test", "//dependent:consumer_test"])


class RequiredLoaderTest(RequiredSelectorCase):
    def test_required_selector_recovers_packages_loading_a_repaired_bzl_file(self):
        self.base_with("")
        module = MODULE.replace('module(name = "fixture")', 'module(name = "fixture", repo_name = "fixture_alias")')
        base = commit({
            **self.selector_files(),
            "MODULE.bazel": module.format(platforms=self.modules["platforms"], digest="0" * 64),
            "shared.bzl": "invalid syntax )\n",
            "bridge.bzl": 'load("shared.bzl", _fixture_test = "fixture_test")\n'
            'fixture_test = _fixture_test\n',
            "loader/BUILD.bazel": 'load (\n    # Use the shared test rule.\n'
            '    "@fixture_alias//:bridge.bzl",\n    "fixture_test",\n)\n'
            'fixture_test(name = "restored_test", size = "small")\n',
        })
        head = commit({"shared.bzl": DEFS})
        self.assert_required_recovery(base, head, [SELECTOR["GAZELLE_TEST"], "//loader:restored_test"])


class RequiredRelatedTest(RequiredSelectorCase):
    def test_required_selector_keeps_a_restored_related_test_of_a_repaired_bzl_file(self):
        self.base_with("")
        lock_classes = SELECTOR["LOCK_CLASSES"]
        base = commit({
            **self.selector_files(),
            "shared.bzl": "invalid syntax )\n",
            f"{lock_classes}/BUILD.bazel": 'load("//:shared.bzl", "fixture_test")\n'
            'fixture_test(name = "lockorder_test", size = "small")\n',
        })
        head = commit({"shared.bzl": DEFS})
        self.assertIn("lockorder_test", SELECTOR["RELATED_TESTS"][lock_classes])
        self.assert_required_recovery(base, head, [SELECTOR["GAZELLE_TEST"], f"//{lock_classes}:lockorder_test"])


class RequiredDispatchTest(RequiredSelectorCase):
    def test_required_selector_recovers_a_dispatch_package_that_does_not_load_without_a_kept_graph(self):
        self.base_with("")
        dispatch = SELECTOR["DISPATCH_WEB"]
        base = commit({
            **self.selector_files(),
            "shared.bzl": "invalid syntax )\n",
            f"{dispatch}/BUILD.bazel": 'load("//:shared.bzl", "fixture_test")\n'
            'fixture_test(name = "web_test", size = "small")\n',
        })
        head = commit({"shared.bzl": DEFS})
        graph = self.work / "dispatch-graph.json"
        marker = self.work / "required-recovery"
        selected = self.select(base, head, LEGION_REQUIRED_RECOVERY_FILE=str(marker), LEGION_DISPATCH_GRAPH=str(graph))
        self.assertEqual(selected, sorted({SELECTOR["GAZELLE_TEST"], f"//{dispatch}:web_test",
                                           *SELECTOR["ALWAYS_REQUIRED"]}))
        self.assertEqual(marker.read_text(), f"{base} {head}\n")
        self.assertFalse(graph.exists())


class RequiredHealthyTest(RequiredSelectorCase):
    def test_required_selector_on_a_base_that_loads_is_the_same_with_the_recovery_file(self):
        self.base_with(HEALTHY)
        base = commit(self.selector_files())
        head = commit({"defs.bzl": DEFS + "\nfixture_library = rule(implementation = _pass)\n"})
        marker = self.work / "required-recovery"
        selected = self.select(base, head)
        self.assertIn(SELECTOR["GAZELLE_TEST"], selected)
        self.assertEqual(self.select(base, head, LEGION_REQUIRED_RECOVERY_FILE=str(marker)), selected)
        self.assertFalse(marker.exists())


class RecoveryWalkTest(RepositoryTest):
    @staticmethod
    def rule(name, inputs=(), kind="fixture_test"):
        attributes = [{"name": "size", "stringValue": "small"}]
        return json.dumps({"type": "RULE", "rule": {"name": name, "ruleClass": kind, "attribute": attributes,
                                                    "ruleInput": list(inputs)}})

    def test_recovery_takes_a_test_that_reaches_a_repaired_package_through_another_repository(self):
        base = commit({"BUILD.bazel": ""})
        head = commit({"broken/BUILD.bazel": ""})
        rows = [
            self.rule("//dependent:consumer_test", ["//broken:payload"]),
            self.rule("//consumer:routed_test", ["@@helper+//:bridge"]),
            self.rule("//other:tool_test", ["@@other+//:lib"]),
            self.rule("@@other+//:lib", kind="fixture_library"),
            self.rule("//healthy:steady_test"),
        ]
        previous = RuleGraph([*rows, json.dumps({"type": "UNLOADED", "package": "//broken"})])
        candidate = RuleGraph([*rows, self.rule("//broken:twice_test")])
        env = {"GITHUB_WORKSPACE": str(Path(__file__).absolute().parents[1]),
               "LEGION_REQUIRED_RECOVERY_FILE": str(self.work / "required-recovery")}
        with (mock.patch.dict(os.environ, env), mock.patch.object(size_ratchet, "base_graph", return_value=previous),
              mock.patch.object(RuleGraph, "load", return_value=candidate)):
            _, restored = SELECTOR["recover_required_tests"](
                base, head, set(), set(), set(), subprocess.CalledProcessError(7, ["bazel", "query"]))
        self.assertEqual(restored, {"//broken:twice_test", "//dependent:consumer_test", "//consumer:routed_test"})


class TouchedPackagesTest(RepositoryTest):
    def test_names_each_package_whose_loading_reads_a_changed_path(self):
        commit({
            "MODULE.bazel": 'module(name = "fixture")\n',
            "BUILD.bazel": "",
            "defs/BUILD.bazel": "",
            "defs/inner.bzl": "",
            "defs/outer.bzl": 'load(":inner.bzl", "inner")\n',
            "near/BUILD.bazel": 'load(\n    "//defs:outer.bzl",\n    "outer",\n)\n',
            "near/below/BUILD.bazel": "",
            "canonical/BUILD.bazel": "load('@@//defs:inner.bzl', 'inner')\n",
            "elsewhere/BUILD.bazel": 'load("@other//defs:inner.bzl", "inner")\n',
            "self_alias/BUILD.bazel": 'load("@fixture//defs:inner.bzl", "inner")\n',
            "canonical_external/BUILD.bazel": 'load("@@fixture//defs:inner.bzl", "inner")\n',
            "comment/BUILD.bazel": '# load("//defs:inner.bzl", "inner")\n',
            "example/BUILD.bazel": "message = '''\nload(\"//defs:inner.bzl\", \"inner\")\n'''\n",
            "elsewhere/data/file.txt": "",
        })
        for case, changes, packages in (
            ("a BUILD file", {"near/BUILD.bazel": "M"}, ["near"]),
            ("the root's BUILD file", {"BUILD.bazel": "M"}, ["."]),
            ("a .bzl file, through another", {"defs/inner.bzl": "M"}, ["canonical", "near", "self_alias"]),
            ("a .bzl file the base lacks", {"defs/gone.bzl": "A"}, ["defs"]),
            ("what a file holds", {"elsewhere/data/file.txt": "M"}, []),
            ("a file that a glob can match", {"elsewhere/data/new.txt": "A"}, ["elsewhere"]),
            ("a package that ends its parent's globs", {"near/below/BUILD.bazel": "D"}, ["near", "near/below"]),
            ("a package the base lacks", {"elsewhere/data/BUILD.bazel": "A"}, ["elsewhere"]),
        ):
            with self.subTest(case=case):
                self.assertEqual([str(package) for package in touched_packages(changes)], packages)


if __name__ == "__main__":
    unittest.main()

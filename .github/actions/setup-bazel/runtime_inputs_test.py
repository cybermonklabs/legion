"""Behavior tests for the shared runner and service input identities.

Run: python3 -B -m unittest discover -s .github/actions/setup-bazel -p runtime_inputs_test.py -v
"""

import contextlib
import copy
import io
import json
import os
from pathlib import Path
import shlex
import subprocess
import tempfile
import unittest
from unittest import mock

import runtime_inputs as runtime


REFERENCE = "example/judge@sha256:" + "a" * 64
PLATFORM_IMAGE = "sha256:" + "b" * 64


def daemon_documents():
    return {
        "Version": "28.0.0",
        "ApiVersion": "1.48",
        "MinAPIVersion": "1.24",
        "GitCommit": "server-build-commit",
        "GoVersion": "go1.23.0",
        "Os": "linux",
        "Arch": "amd64",
        "Components": [
            {"Name": "Engine", "Version": "28.0.0", "Details": {
                "GitCommit": "engine-commit", "GoVersion": "go1.23.0",
                "BuildTime": "excluded-build-time", "ID": "excluded-component-id",
                "Endpoint": "tcp://daemon.internal.example:2376",
            }},
            {"Name": "containerd", "Version": "2.0.0", "Details": {"GitCommit": "containerd-commit"}},
        ],
    }, {
        "Architecture": "x86_64", "OSType": "linux", "KernelVersion": "6.8.0",
        "OperatingSystem": "Ubuntu 24.04", "ServerVersion": "28.0.0", "Driver": "overlay2",
        "CgroupDriver": "systemd", "CgroupVersion": "2", "DefaultRuntime": "runc",
        "Runtimes": {"runc": {
            "path": "runc", "runtimeArgs": [],
            "status": {"id": "excluded-runtime-id", "containers": 1},
        }},
        "SecurityOptions": ["name=seccomp,profile=builtin", "name=cgroupns"],
        "InitBinary": "docker-init", "InitCommit": {"ID": "init-commit", "Expected": "init-commit"},
        "ContainerdCommit": {"ID": "containerd-commit", "Expected": "containerd-commit"},
        "RuncCommit": {"ID": "runc-commit", "Expected": "runc-commit"},
        "LiveRestoreEnabled": False, "Isolation": "default",
        "ID": "excluded-daemon-id", "Name": "excluded-daemon-name", "SystemTime": "excluded-system-time",
        "Containers": 1, "ContainersRunning": 1, "ContainersPaused": 0, "ContainersStopped": 0,
        "Images": 4, "MemTotal": 1024, "NCPU": 2,
        "DockerRootDir": "/excluded/daemon-root",
        "HTTPProxy": "http://proxy.internal.example:8080",
        "Labels": ["excluded-label"],
    }


def image_document():
    return {
        "Id": PLATFORM_IMAGE, "Architecture": "amd64", "Os": "linux",
        "Config": {
            "Env": ["MODE=test", "LANG=C"], "Entrypoint": ["/judge"], "Cmd": ["run"],
            "User": "1000", "WorkingDir": "/work",
            "Hostname": "excluded-container-id", "Labels": {"endpoint": "excluded-endpoint"},
        },
        "Created": "excluded-image-time", "Container": "excluded-container-id",
        "NetworkSettings": {"IPAddress": "excluded-endpoint"},
    }


class RuntimeInputsTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory(
            prefix="runtime-inputs-", dir=os.environ.get("TEST_TMPDIR") or os.environ.get("TMPDIR"),
        )
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        environment = mock.patch.dict(os.environ, {
            "LEGION_TEST_OMP": "", "GIT_TEMPLATE_DIR": str(self.root / "absent-templates"),
        })
        environment.start()
        self.addCleanup(environment.stop)

    def file(self, name, contents=b"fixture bytes", executable=False):
        path = self.root / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(contents)
        if executable:
            path.chmod(0o755)
        return path

    def absent_runner(self):
        with mock.patch.object(runtime.shutil, "which", return_value=None):
            return runtime.runner_inputs()

    def daemon(self, version=None, info=None):
        default_version, default_info = daemon_documents()
        version = default_version if version is None else version
        info = default_info if info is None else info
        run = mock.Mock(side_effect=[
            subprocess.CompletedProcess([], 0, json.dumps(document)) for document in (version, info)
        ])
        value = runtime.docker_daemon_inputs("/fixture/docker", run)
        return value

    def test_canonical_dict_order_and_version_prefix(self):
        left = {"schema": 1, "tools": {"node": {"libraries": {}, "bytes": "abc"}, "jj": None}}
        right = {"tools": {"jj": None, "node": {"bytes": "abc", "libraries": {}}}, "schema": 1}
        self.assertEqual(runtime.canonical(left), runtime.canonical(right))
        self.assertEqual(runtime.identity(left), runtime.identity(right))
        self.assertRegex(runtime.identity(left), r"^v1:sha256:[0-9a-f]{64}$")

    def test_node_executable_bytes_change_runner_identity(self):
        executable = self.file("node", b"first executable", executable=True)
        with mock.patch.object(runtime.shutil, "which", side_effect=lambda tool: str(executable) if tool == "node" else None):
            before = runtime.runner_inputs()
            executable.write_bytes(b"changed executable")
            after = runtime.runner_inputs()
        self.assertIsNotNone(before["tools"]["node"])
        self.assertNotEqual(runtime.identity(before), runtime.identity(after))

    def test_compiler_selected_objects_linker_scripts_and_header_payloads(self):
        helper = self.file("compiler/cc1", b"compiler helper", executable=True)
        linker = self.file("compiler/collect2", b"linker helper", executable=True)
        crti = self.file("compiler/crti.o", b"startup object")
        crtbegin = self.file("compiler/crtbeginS.o", b"compiler startup object")
        custom_start = self.file("compiler/custom-start.o", b"specs-selected startup object")
        shared = self.file("sysroot/lib/libc.so.6", b"shared C runtime")
        archive = self.file("sysroot/lib/libc_nonshared.a", b"!<arch>\nC runtime support")
        script = self.file(
            "sysroot/lib/libc.so",
            f"/* GNU ld script */ GROUP ( {shared} AS_NEEDED ( {archive} ) )\n".encode(),
        )
        builtin = self.file("compiler/include/stddef.h", b"compiler builtin header")
        system = self.file("sysroot/usr/include/features.h", b"system header")
        nested = self.file("sysroot/usr/include/sys/types.h", b"nested system header")
        precompiled_gch = self.file("sysroot/usr/include/header.gch/precompiled", b"precompiled header directory")
        precompiled_pch = self.file("sysroot/usr/include/header.pch", b"precompiled header file")
        cache = self.file("sysroot/usr/include/.cache/cache-data", b"derived cache")
        (system.parent / "sys-alias").symlink_to(nested.parent, target_is_directory=True)
        selected = {
            "cc1": helper, "collect2": linker, "crti.o": crti, "crtbeginS.o": crtbegin,
            "libc.so": script,
        }
        temporary_object = self.root / "uncreated-temporary-object.o"
        header_roots = [builtin.parent, system.parent]

        def compiler_output(arguments):
            name = arguments[-1].split("=", 1)[1]
            return str(selected[name]) if name in selected else name

        def compiler_probe(arguments, **kwargs):
            if "-E" in arguments:
                report = "\n".join([
                    "compiler version banner", '#include "..." search starts here:',
                    "#include <...> search starts here:",
                    *(f" {root}" for root in header_roots), "End of search list.",
                ])
            else:
                report = "\n".join([
                    "compiler version banner",
                    shlex.join([str(linker), str(custom_start), str(temporary_object), "-lc", "-o", "/dev/null"]),
                    "COLLECT_GCC_OPTIONS='-o' '/dev/null'",
                ])
            return subprocess.CompletedProcess(arguments, 0, "", report)

        probe = compiler_probe
        with mock.patch.object(runtime, "output", side_effect=compiler_output):
            with mock.patch.object(runtime.shutil, "which", return_value=None):
                before = runtime.compiler_inputs("/fixture/gcc", probe)
                self.assertEqual(before["crti.o"], runtime.executable_inputs(crti))
                self.assertIn(str(custom_start), before["link_inputs"])
                self.assertIn(str(shared), before["link_inputs"])
                self.assertIn(str(archive), before["link_inputs"])
                self.assertIn("sys/types.h", before["headers"][1]["files"])
                self.assertIn("sys-alias/types.h", before["headers"][1]["files"])
                self.assertIsNone(before["libgcc.a"])
                temporary_object = self.root / "different-uncreated-temporary-object.o"
                self.assertEqual(runtime.identity(before), runtime.identity(runtime.compiler_inputs("/fixture/gcc", probe)))
                for path in (
                    helper, crti, crtbegin, custom_start, script, shared, archive,
                    builtin, system, nested, precompiled_gch, precompiled_pch,
                ):
                    with self.subTest(compiler_input=path):
                        previous = runtime.identity(runtime.compiler_inputs("/fixture/gcc", probe))
                        path.write_bytes(path.read_bytes() + b" changed")
                        self.assertNotEqual(previous, runtime.identity(runtime.compiler_inputs("/fixture/gcc", probe)))
                previous = runtime.identity(runtime.compiler_inputs("/fixture/gcc", probe))
                cache.write_bytes(b"changed derived compiler cache")
                self.assertEqual(previous, runtime.identity(runtime.compiler_inputs("/fixture/gcc", probe)))
                header_roots.reverse()
                self.assertNotEqual(previous, runtime.identity(runtime.compiler_inputs("/fixture/gcc", probe)))
        self.assertIsNone(runtime.compiler_inputs(None, probe))

    def test_compiler_header_payload_refuses_broad_roots_and_escaping_links(self):
        with mock.patch.object(Path, "home", return_value=self.root):
            with self.assertRaisesRegex(ValueError, "dedicated include directories"):
                runtime.compiler_header_inputs([self.root])
        header = self.file("headers/header.h")
        outside = self.root / "outside-include-roots"
        outside.mkdir()
        (header.parent / "escape").symlink_to(outside, target_is_directory=True)
        with self.assertRaisesRegex(ValueError, "leaves its include roots"):
            runtime.compiler_header_inputs([header.parent])

    def test_omp_optional_and_invalid_paths(self):
        self.assertIsNone(runtime.omp_inputs())
        self.assertIsNone(runtime.omp_inputs(""))
        missing = self.root / "missing-omp"
        not_executable = self.file("not-executable")
        for path in (missing, not_executable, self.root):
            with self.subTest(path=path), self.assertRaisesRegex(ValueError, "LEGION_TEST_OMP.*executable"):
                runtime.omp_inputs(str(path))
        with mock.patch.dict(os.environ, {"LEGION_TEST_OMP": str(missing)}):
            with self.assertRaisesRegex(ValueError, "LEGION_TEST_OMP"):
                runtime.runner_inputs()

    def test_omp_executable_and_install_payload_bytes(self):
        executable = self.file("omp-install/bin/omp", executable=True)
        payload = self.file("omp-install/lib/payload.js", b"payload one")
        before = runtime.omp_inputs(str(executable))
        self.assertEqual(before["executable"], runtime.executable_inputs(executable))
        self.assertEqual(before["install_tree"]["lib/payload.js"], runtime.file_digest(payload))
        payload.write_bytes(b"payload two")
        changed_payload = runtime.omp_inputs(str(executable))
        self.assertNotEqual(runtime.identity(before), runtime.identity(changed_payload))
        executable.write_bytes(b"new executable bytes")
        self.assertNotEqual(runtime.identity(changed_payload), runtime.identity(runtime.omp_inputs(str(executable))))

    def test_omp_prefix_local_symlink_includes_its_payload(self):
        executable = self.file("interpreter", executable=True)
        link = self.root / "omp-install/bin/omp"
        link.parent.mkdir(parents=True)
        link.symlink_to(executable)
        payload = self.file("omp-install/lib/payload.js", b"payload one")
        before = runtime.omp_inputs(str(link))
        self.assertIn("lib/payload.js", before["install_tree"])
        payload.write_bytes(b"payload two")
        self.assertNotEqual(runtime.identity(before), runtime.identity(runtime.omp_inputs(str(link))))

    def test_omp_symlink_preserves_outer_install_payload(self):
        executable = self.file("omp-install/lib/package/bin/omp", executable=True)
        link = self.root / "omp-install/bin/omp"
        link.parent.mkdir(parents=True)
        link.symlink_to(executable)
        payload = self.file("omp-install/lib/shared.js", b"shared payload one")
        before = runtime.omp_inputs(str(link))
        self.assertIn("lib/shared.js", before["install_tree"])
        payload.write_bytes(b"shared payload two")
        self.assertNotEqual(runtime.identity(before), runtime.identity(runtime.omp_inputs(str(link))))

    def test_omp_external_symlink_uses_resolved_install_prefix(self):
        executable = self.file("omp-install/bin/omp", executable=True)
        self.file("omp-install/lib/payload.js")
        link = self.root / "omp-link"
        link.symlink_to(executable)
        self.assertEqual(runtime.omp_inputs(str(executable)), runtime.omp_inputs(str(link)))

    def test_omp_does_not_hash_shared_local_prefix(self):
        home = self.root / "home"
        executable = self.file("home/.local/bin/omp", executable=True)
        self.file("home/.local/unrelated", b"not an OMP payload")
        with mock.patch.object(Path, "home", return_value=home):
            self.assertIsNone(runtime.omp_inputs(str(executable))["install_tree"])
        standalone = self.file("standalone-omp", executable=True)
        self.assertIsNone(runtime.omp_inputs(str(standalone))["install_tree"])

    def test_python_probe_resolves_interpreter_and_runtime_bytes(self):
        executable = self.file("python-real", executable=True)
        link = self.root / "python-link"
        link.symlink_to(executable)
        libpq = self.file("libpq.so", b"libpq original")
        extension = self.file("_ctypes.so", b"extension original")
        dependency = self.file("dependency.so", b"dependency original")
        stdlib = self.file("json.py", b"stdlib original")
        extension.write_bytes(b"\x7fELF extension original")
        probe_value = {
            "executable": str(link),
            "version_info": {"major": 3, "minor": 12, "micro": 1, "releaselevel": "final", "serial": 0},
            "libpq": str(libpq), "modules": {"_ctypes": str(extension), "json": str(stdlib), "yaml": None},
            "stdlib_roots": [], "site_roots": [], "yaml_roots": [],
        }
        probe = lambda args: json.dumps(probe_value)
        loader = mock.Mock(return_value=subprocess.CompletedProcess(
            [], 0, f"libdependency.so => {dependency} (0x00000000)\n",
        ))
        with mock.patch.object(runtime.subprocess, "run", loader):
            before = runtime.python_inputs("/fixture/python-shim", probe)
            self.assertEqual(before["executable"], runtime.executable_inputs(executable))
            self.assertIsNone(before["modules"]["yaml"])
            self.assertEqual(before["modules"]["_ctypes"]["libraries"][str(dependency)], runtime.file_digest(dependency))
            for path in (executable, libpq, extension, dependency, stdlib):
                with self.subTest(path=path.name):
                    previous = runtime.identity(runtime.python_inputs("/fixture/python-shim", probe))
                    path.write_bytes(path.read_bytes() + b" upgrade")
                    self.assertNotEqual(previous, runtime.identity(runtime.python_inputs("/fixture/python-shim", probe)))
            previous = runtime.identity(runtime.python_inputs("/fixture/python-shim", probe))
            probe_value["version_info"]["micro"] = 2
            self.assertNotEqual(previous, runtime.identity(runtime.python_inputs("/fixture/python-shim", probe)))
            probe_value["libpq"] = None
            self.assertIsNone(runtime.python_inputs("/fixture/python-shim", probe)["libpq"])
        self.assertIsNone(runtime.python_inputs(None, probe))

    def test_python_payloads_include_nested_modules_but_not_caches_or_other_packages(self):
        executable = self.file("python-real", executable=True)
        stdlib_init = self.file("python-runtime/json/__init__.py", b"json entry")
        yaml_init = self.file("site-packages/yaml/__init__.py", b"yaml entry")
        nested_files = [
            self.file("python-runtime/json/decoder.py", b"json decoder"),
            self.file("python-runtime/ctypes/util.py", b"ctypes library resolver"),
            self.file("python-runtime/urllib/parse.py", b"urllib parser"),
            self.file("python-runtime/ipaddress.py", b"urllib dependency"),
            self.file("python-runtime/re/_compiler.py", b"regular expression compiler"),
            self.file("python-runtime/lib-dynload/extension.so", b"extension payload"),
            self.file("site-packages/yaml/loader.py", b"yaml loader"),
        ]
        excluded_files = [
            self.file("python-runtime/json/__pycache__/decoder.cpython-312.pyc"),
            self.file("python-runtime/json/decoder.pyc"),
            self.file("python-runtime/json/decoder.pyo"),
            self.file("python-runtime/site-packages/unrelated/__init__.py"),
            self.file("python-runtime/dist-packages/unrelated/__init__.py"),
            self.file("python-runtime/vendor/unrelated/__init__.py"),
            self.file("site-packages/yaml/__pycache__/loader.cpython-312.pyc"),
        ]
        probe_value = {
            "executable": str(executable), "version_info": {"major": 3}, "libpq": None,
            "modules": {"json": str(stdlib_init), "yaml": str(yaml_init)},
            "stdlib_roots": [str(stdlib_init.parent.parent)],
            "site_roots": [str(self.root / "python-runtime/vendor")],
            "yaml_roots": [str(yaml_init.parent)],
        }
        probe = lambda args: json.dumps(probe_value)
        value = runtime.python_inputs("/fixture/python", probe)
        self.assertIn("json/decoder.py", value["payloads"]["stdlib"][0])
        self.assertIn("loader.py", value["payloads"]["yaml"][0])
        self.assertNotIn("__pycache__", runtime.canonical(value).decode())
        for path in nested_files:
            with self.subTest(payload=path):
                before = runtime.identity(runtime.python_inputs("/fixture/python", probe))
                path.write_bytes(path.read_bytes() + b" changed")
                self.assertNotEqual(before, runtime.identity(runtime.python_inputs("/fixture/python", probe)))
        before = runtime.identity(runtime.python_inputs("/fixture/python", probe))
        for path in excluded_files:
            path.write_bytes(path.read_bytes() + b" irrelevant cache or application change")
        self.assertEqual(before, runtime.identity(runtime.python_inputs("/fixture/python", probe)))

    def test_python_payload_walks_refuse_broad_roots_and_directory_symlinks(self):
        with mock.patch.object(Path, "home", return_value=self.root):
            with self.assertRaisesRegex(ValueError, "dedicated, unpacked runtime directory"):
                runtime.python_tree_inputs(self.root)
        self.file("python-runtime/json/__init__.py")
        package = self.root / "python-runtime/json"
        elsewhere = self.root / "not-a-runtime"
        elsewhere.mkdir()
        (package / "linked").symlink_to(elsewhere, target_is_directory=True)
        with self.assertRaisesRegex(ValueError, "directory symlinks"):
            runtime.python_tree_inputs(package)

    def test_probe_and_required_image_timeouts_fail_without_exporting(self):
        for kind in ("runner", "services"):
            with self.subTest(kind=kind):
                stdout, stderr = io.StringIO(), io.StringIO()
                timeout = subprocess.TimeoutExpired(["fixture", "excluded-container-id"], runtime.COMMAND_TIMEOUT_SECONDS)
                target = "runner_inputs" if kind == "runner" else "output"
                arguments = ["runner"] if kind == "runner" else [
                    "services", "--docker-images-json", json.dumps({"judge": REFERENCE}),
                ]
                with mock.patch.object(runtime, target, side_effect=timeout):
                    with contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
                        with self.assertRaises(SystemExit) as result:
                            runtime.main(arguments)
                self.assertEqual(result.exception.code, 2)
                self.assertIn("runtime input inspection timed out", stderr.getvalue())
                self.assertNotIn("excluded-container-id", stderr.getvalue())
                self.assertEqual(stdout.getvalue(), "")

    def test_daemon_component_order_and_volatile_fields_do_not_change_identity(self):
        version, info = daemon_documents()
        before = self.daemon(version, info)
        self.assertEqual([component["Name"] for component in before["version"]["Components"]], ["Engine", "containerd"])
        version["Components"].reverse()
        version["Components"][1]["Details"]["BuildTime"] = "another-excluded-build-time"
        info["SecurityOptions"].reverse()
        for field in ("ID", "Name", "SystemTime", "Containers", "ContainersRunning", "ContainersPaused", "ContainersStopped", "Images", "MemTotal", "NCPU", "HTTPProxy", "Labels"):
            info[field] = "different excluded value"
        after = self.daemon(version, info)
        self.assertEqual(runtime.identity(before), runtime.identity(after))
        encoded = runtime.canonical(before).decode()
        for omitted in ("excluded-", "internal.example", "BuildTime", "HTTPProxy", "Containers", "MemTotal", "NCPU"):
            self.assertNotIn(omitted, encoded)

    def test_daemon_behavioral_fields_change_identity(self):
        baseline = runtime.identity(self.daemon())
        version, info = daemon_documents()
        stable_info = self.daemon()["settings"]
        for field in stable_info:
            with self.subTest(info_field=field):
                changed = copy.deepcopy(info)
                value = changed[field]
                if isinstance(value, bool):
                    changed[field] = not value
                elif field == "Runtimes":
                    changed[field]["runc"]["path"] = "new-runc"
                elif isinstance(value, dict):
                    changed[field]["ID"] = "new-commit"
                elif isinstance(value, list):
                    changed[field] = value + ["name=new-behavior"]
                else:
                    changed[field] = value + "-new"
                self.assertNotEqual(baseline, runtime.identity(self.daemon(version, changed)))
        for field in ("Version", "ApiVersion", "MinAPIVersion", "GitCommit", "GoVersion", "Os", "Arch"):
            with self.subTest(version_field=field):
                changed = copy.deepcopy(version)
                changed[field] += "-new"
                self.assertNotEqual(baseline, runtime.identity(self.daemon(changed, info)))
        for field in ("Name", "Version", "Details"):
            with self.subTest(component_field=field):
                changed = copy.deepcopy(version)
                if field == "Details":
                    changed["Components"][0][field]["GitCommit"] = "new-commit"
                else:
                    changed["Components"][0][field] += "-new"
                self.assertNotEqual(baseline, runtime.identity(self.daemon(changed, info)))

    def test_absent_tools_and_unreachable_daemon_are_optional(self):
        inputs = self.absent_runner()
        self.assertTrue(all(value is None for value in inputs["tools"].values()))
        for name in ("omp", "python", "docker_daemon", "compiler", "git_helpers"):
            self.assertIsNone(inputs[name])
        self.assertIsNone(runtime.docker_daemon_inputs())
        for responses in (
            [subprocess.CompletedProcess([], 1, "", "daemon unavailable")],
            [subprocess.CompletedProcess([], 0, "{}"), subprocess.CompletedProcess([], 1, "", "daemon unavailable")],
            [OSError("daemon unavailable")],
            [subprocess.TimeoutExpired(["docker", "version"], runtime.COMMAND_TIMEOUT_SECONDS)],
            [
                subprocess.CompletedProcess([], 0, "{}"),
                subprocess.TimeoutExpired(["docker", "info"], runtime.COMMAND_TIMEOUT_SECONDS),
            ],
        ):
            with self.subTest(responses=responses):
                self.assertIsNone(runtime.docker_daemon_inputs("/fixture/docker", mock.Mock(side_effect=responses)))
        docker = self.file("docker", executable=True)
        with mock.patch.object(runtime.shutil, "which", side_effect=lambda name: str(docker) if name == "docker" else None):
            with mock.patch.object(runtime.subprocess, "run", return_value=subprocess.CompletedProcess([], 1, "")):
                inputs = runtime.runner_inputs()
        self.assertIsNotNone(inputs["tools"]["docker"])
        self.assertIsNone(inputs["docker_daemon"])
        with mock.patch.object(runtime, "runner_inputs", return_value=inputs):
            stdout = io.StringIO()
            with contextlib.redirect_stdout(stdout):
                runtime.main(["runner"])
        self.assertEqual(len(stdout.getvalue().splitlines()), 3)
        self.assertRegex(stdout.getvalue().splitlines()[0], r"^LEGION_RUNNER_TOOLS=v1:sha256:[0-9a-f]{64}$")

    def test_require_reports_every_missing_input_without_exporting(self):
        inputs = self.absent_runner()
        del inputs["tools"]["node"]
        for name in (*runtime.RUNNER_TOOLS, "omp", "python", "libpq", "docker_daemon"):
            with self.subTest(required=name), mock.patch.object(runtime, "runner_inputs", return_value=inputs):
                stdout, stderr = io.StringIO(), io.StringIO()
                with contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
                    with self.assertRaises(SystemExit) as failure:
                        runtime.main(["runner", "--require", name])
                self.assertEqual(failure.exception.code, 2)
                self.assertIn("missing required runner inputs: " + name, stderr.getvalue())
                self.assertEqual(stdout.getvalue(), "")
        with mock.patch.object(runtime, "runner_inputs", return_value=inputs):
            stdout, stderr = io.StringIO(), io.StringIO()
            with contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
                with self.assertRaises(SystemExit) as failure:
                    runtime.main(["runner", "--require", "omp", "--require", "libpq", "--require", "omp"])
            self.assertEqual(failure.exception.code, 2)
            self.assertIn("missing required runner inputs: libpq, omp", stderr.getvalue())
            self.assertEqual(stdout.getvalue(), "")

    def test_require_libpq_and_daemon_distinguishes_them_from_their_clients(self):
        inputs = self.absent_runner()
        inputs["tools"]["docker"] = {"bytes": "declared-docker", "libraries": {}}
        inputs["python"] = {"libpq": None}
        with mock.patch.object(runtime, "runner_inputs", return_value=inputs):
            stdout, stderr = io.StringIO(), io.StringIO()
            with contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
                with self.assertRaises(SystemExit) as failure:
                    runtime.main([
                        "runner", "--require", "docker", "--require", "python",
                        "--require", "libpq", "--require", "docker_daemon",
                    ])
        self.assertEqual(failure.exception.code, 2)
        self.assertIn("missing required runner inputs: docker_daemon, libpq", stderr.getvalue())
        self.assertEqual(stdout.getvalue(), "")

    def test_invalid_omp_cli_fails_without_exporting(self):
        for path in (self.root / "missing", self.file("non-executable")):
            with self.subTest(path=path), mock.patch.dict(os.environ, {"LEGION_TEST_OMP": str(path)}):
                with mock.patch.object(runtime.shutil, "which", return_value=None):
                    stdout, stderr = io.StringIO(), io.StringIO()
                    with contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
                        with self.assertRaises(SystemExit) as failure:
                            runtime.main(["runner"])
            self.assertEqual(failure.exception.code, 2)
            self.assertIn("LEGION_TEST_OMP", stderr.getvalue())
            self.assertEqual(stdout.getvalue(), "")

    def test_pinned_docker_image_and_run_settings_merge_deterministically(self):
        document = image_document()
        inspect = lambda reference: document
        images, defaults = runtime.docker_image_inputs({"judge": REFERENCE}, inspect)
        self.assertEqual(images, {"judge": {"reference": REFERENCE, "platform_image": PLATFORM_IMAGE}})
        run = {"cpus": "2", "memory": "4g", "read_only": True}
        actual = runtime.service_inputs({}, None, docker_images={"judge": REFERENCE}, inspect_image=inspect, extra_settings={"judge": run})
        expected = (
            runtime.identity({"schema": 1, "images": images}),
            runtime.identity({"schema": 1, "settings": {"judge": {"image": defaults["judge"], "run": run}}}),
        )
        self.assertEqual(actual, expected)
        document["Config"]["Env"].reverse()
        reordered_run = dict(reversed(tuple(run.items())))
        self.assertEqual(actual, runtime.service_inputs({}, None, docker_images={"judge": REFERENCE}, inspect_image=inspect, extra_settings={"judge": reordered_run}))
        encoded = runtime.canonical({"images": images, "settings": defaults}).decode()
        self.assertNotIn("excluded-", encoded)
        self.assertNotIn("NetworkSettings", encoded)
        self.assertEqual(runtime.service_inputs({}, None), (
            runtime.identity({"schema": 1, "images": {}}), runtime.identity({"schema": 1, "settings": {}}),
        ))

    def test_docker_image_digests_defaults_and_run_settings_change_identity(self):
        document = image_document()
        run = {"cpus": "2", "memory": "4g", "read_only": True}

        def inputs(reference=REFERENCE, settings=None, image=None):
            return runtime.service_inputs(
                {}, None, docker_images={"judge": reference}, extra_settings={"judge": run if settings is None else settings},
                inspect_image=lambda ref: document if image is None else image,
            )

        baseline = inputs()
        self.assertNotEqual(baseline[0], inputs(REFERENCE.replace("a" * 64, "c" * 64))[0])
        changed = copy.deepcopy(document)
        changed["Id"] = "sha256:" + "d" * 64
        self.assertNotEqual(baseline[0], inputs(image=changed)[0])
        for field, value in (("Env", ["MODE=changed"]), ("Entrypoint", ["/other"]), ("Cmd", ["other"]), ("User", "2000"), ("WorkingDir", "/other")):
            with self.subTest(config_field=field):
                changed = copy.deepcopy(document)
                changed["Config"][field] = value
                self.assertNotEqual(baseline[1], inputs(image=changed)[1])
        for field in ("Architecture", "Os"):
            with self.subTest(image_field=field):
                changed = copy.deepcopy(document)
                changed[field] += "-changed"
                self.assertNotEqual(baseline[1], inputs(image=changed)[1])
        for field, value in (("cpus", "4"), ("memory", "8g"), ("read_only", False)):
            with self.subTest(run_field=field):
                self.assertNotEqual(baseline[1], inputs(settings={**run, field: value})[1])

    def test_docker_images_reject_unpinned_invalid_and_duplicate_inputs(self):
        inspect = lambda reference: image_document()
        for reference in ("example/judge:latest", "example/judge@sha256:" + "A" * 64, "example/judge@sha256:" + "a" * 63, None):
            with self.subTest(reference=reference), self.assertRaisesRegex(ValueError, "pinned sha256"):
                runtime.service_inputs({}, None, docker_images={"judge": reference}, inspect_image=inspect)
        for digest in ("not-an-image-digest", "sha256:" + "A" * 64, None):
            with self.subTest(digest=digest), self.assertRaisesRegex(ValueError, "platform sha256"):
                runtime.docker_image_inputs({"judge": REFERENCE}, lambda ref: {"Id": digest})
        with self.assertRaisesRegex(ValueError, "duplicate service input: judge"):
            runtime.service_inputs({}, None, extra_images={"judge": "already declared"}, docker_images={"judge": REFERENCE}, inspect_image=inspect)
        with self.assertRaisesRegex(ValueError, "duplicate service input: judge"):
            runtime.service_inputs({"judge": {"id": "excluded-container-id"}}, None, docker_images={"judge": REFERENCE}, inspect_image=inspect)

    def test_inspection_errors_do_not_print_container_ids(self):
        stdout, stderr = io.StringIO(), io.StringIO()
        failure = subprocess.CalledProcessError(1, ["docker", "inspect", "excluded-container-id"])
        with mock.patch.object(runtime, "output", side_effect=failure):
            with contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
                with self.assertRaises(SystemExit) as result:
                    runtime.main(["services", "--services-json", json.dumps({"postgres": {"id": "excluded-container-id"}})])
        self.assertEqual(result.exception.code, 2)
        self.assertIn("could not inspect a required runtime input", stderr.getvalue())
        self.assertNotIn("excluded-container-id", stderr.getvalue())
        self.assertEqual(stdout.getvalue(), "")

    def test_existing_container_inputs_omit_coordinates_and_sort_environment(self):
        container = {
            "Image": PLATFORM_IMAGE,
            "Config": {**image_document()["Config"], "Image": REFERENCE},
            "HostConfig": {"Memory": 1024, "ReadonlyRootfs": True, "NetworkMode": "excluded-network"},
            "Id": "excluded-container-id", "NetworkSettings": {"IPAddress": "excluded-endpoint"},
        }
        before = runtime.service_inputs({"postgres": {"id": "first-container"}}, lambda name: container)
        container["Config"]["Env"].reverse()
        container["Id"] = "different-container"
        container["NetworkSettings"] = {"IPAddress": "different-endpoint"}
        after = runtime.service_inputs({"postgres": {"id": "second-container"}}, lambda name: container)
        self.assertEqual(before, after)
        container["HostConfig"]["Memory"] = 2048
        self.assertNotEqual(after[1], runtime.service_inputs({"postgres": {"id": "second-container"}}, lambda name: container)[1])

    def git_checkout(self):
        root = self.root / "checkout"
        root.mkdir()
        home = self.root / "home"
        home.mkdir()
        environment = {
            name: value for name, value in os.environ.items()
            if not name.startswith(("GIT_", "LEGION_", "JJ_", "GH_", "GITHUB_"))
        }
        environment.update({
            "HOME": str(home), "XDG_CONFIG_HOME": str(home / ".config"),
            "XDG_STATE_HOME": str(home / ".local/state"), "GIT_CONFIG_NOSYSTEM": "1",
            "GIT_AUTHOR_NAME": "Fixture", "GIT_AUTHOR_EMAIL": "fixture@example.invalid",
            "GIT_COMMITTER_NAME": "Fixture", "GIT_COMMITTER_EMAIL": "fixture@example.invalid",
            "GIT_ALLOW_PROTOCOL": "file",
        })
        patcher = mock.patch.dict(os.environ, environment, clear=True)
        patcher.start()
        self.addCleanup(patcher.stop)

        def git(*arguments):
            subprocess.run(["git", *arguments], cwd=root, check=True, capture_output=True, timeout=10)

        git("init", "-q", "-b", "main")
        (root / ".gitignore").write_text("ignored.txt\n")
        (root / "tracked.txt").write_text("first\n")
        git("add", ".gitignore", "tracked.txt")
        git("commit", "-q", "-m", "first")
        return root, git

    def test_checkout_identity_covers_live_checkout_facts_but_not_ignored_bytes(self):
        root, git = self.git_checkout()
        baseline = runtime.identity(runtime.checkout_inputs(root))
        (root / "ignored.txt").write_text("unread ignored bytes\n")
        self.assertEqual(baseline, runtime.identity(runtime.checkout_inputs(root)))
        os.utime(root / "tracked.txt", ns=(1, 1))
        git("status", "--porcelain")
        self.assertEqual(baseline, runtime.identity(runtime.checkout_inputs(root)))

        (root / "tracked.txt").write_text("worktree\n")
        worktree = runtime.identity(runtime.checkout_inputs(root))
        self.assertNotEqual(baseline, worktree)
        git("add", "tracked.txt")
        indexed = runtime.identity(runtime.checkout_inputs(root))
        self.assertNotEqual(worktree, indexed)
        (root / "untracked.txt").write_text("first untracked bytes\n")
        untracked = runtime.identity(runtime.checkout_inputs(root))
        self.assertNotEqual(indexed, untracked)
        (root / "untracked.txt").write_text("changed untracked bytes\n")
        self.assertNotEqual(untracked, runtime.identity(runtime.checkout_inputs(root)))
        git("add", "untracked.txt")
        git("commit", "-q", "-m", "second")
        committed = runtime.identity(runtime.checkout_inputs(root))
        git("checkout", "-q", "--detach")
        self.assertNotEqual(committed, runtime.identity(runtime.checkout_inputs(root)))

    def test_checkout_verification_refuses_missing_invalid_and_stale_state(self):
        root, _ = self.git_checkout()
        current = runtime.identity(runtime.checkout_inputs(root))
        runtime.verify_checkout(root, current)
        for value in ("", "not-an-identity"):
            with self.subTest(value=value), self.assertRaisesRegex(ValueError, "missing or invalid"):
                runtime.verify_checkout(root, value)
        (root / "tracked.txt").write_text("changed after export\n")
        with self.assertRaisesRegex(ValueError, "stale"):
            runtime.verify_checkout(root, current)
        stdout, stderr = io.StringIO(), io.StringIO()
        with mock.patch.dict(os.environ, {"LEGION_CHECKOUT_STATE": current}):
            with contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
                with self.assertRaises(SystemExit) as failure:
                    runtime.main(["checkout", "--root", str(root), "--verify"])
        self.assertEqual(failure.exception.code, 2)
        self.assertIn("LEGION_CHECKOUT_STATE is stale", stderr.getvalue())
        self.assertEqual(stdout.getvalue(), "")


if __name__ == "__main__":
    unittest.main()

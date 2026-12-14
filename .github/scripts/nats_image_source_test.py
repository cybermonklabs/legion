#!/usr/bin/env python3
"""Use real Go modules and binaries; only the Docker transport is a fixture.

The transport copies previously built Go binaries and owns disposable container state.
It does not establish that any image contains those binaries; the image targets do that.
"""

import contextlib
import hashlib
import importlib.util
import io
import json
import os
from pathlib import Path
import shutil
import stat
import subprocess
import sys
import tempfile
import unittest
from unittest import mock
import zipfile

sys.dont_write_bytecode = True
SPEC = importlib.util.spec_from_file_location(
    "nats_image_source", Path(__file__).absolute().with_name("nats-image-source.py")
)
HELPER = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(HELPER)
NATS = "github.com/nats-io/nats.go"
FORK = "github.com/example/image-source-fixture"
IMAGE_ID = "sha256:" + "1" * 64
CONTAINER_ID = "2" * 64


def command(argv, cwd, env):
    return subprocess.run(argv, cwd=cwd, env=env, check=True, capture_output=True, text=True)


def tree_snapshot(root):
    result = {}
    for path in root.rglob("*"):
        mode = path.lstat().st_mode
        if stat.S_ISLNK(mode):
            content = ("link", os.readlink(path))
        elif stat.S_ISREG(mode):
            content = ("file", path.read_bytes())
        else:
            content = ("directory",)
        result[str(path.relative_to(root))] = (stat.S_IMODE(mode), content)
    return result


class GoFixture(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.temp = tempfile.TemporaryDirectory(
            prefix="image-source-fixture.",
            dir=os.environ.get("TEST_TMPDIR") or os.environ.get("TMPDIR"),
        )
        cls.root = Path(cls.temp.name)
        cls.env = {key: value for key, value in os.environ.items() if not key.startswith("GIT_")}
        cls.env.update(
            GOWORK="off", GOFLAGS="", GOENV="off", GOTOOLCHAIN="local", GOSUMDB="off",
            GOPRIVATE="", GONOPROXY="none", GONOSUMDB="none",
            GOPROXY=(cls.root / "proxy").as_uri(), GOMODCACHE=str(cls.root / "modcache"),
            GOCACHE=str(cls.root / "gocache"), GIT_CONFIG_GLOBAL=os.devnull,
            GIT_CONFIG_NOSYSTEM="1",
        )
        for module, version, value in ((NATS, "v1.0.0", 1), (FORK, "v1.2.3", 7)):
            folder = cls.root / "proxy" / module / "@v"
            folder.mkdir(parents=True)
            mod = f"module {NATS}\n\ngo 1.24.0\n"
            (folder / f"{version}.mod").write_text(mod)
            (folder / f"{version}.info").write_text(json.dumps({
                "Version": version, "Time": "2026-01-01T00:00:00Z",
            }))
            (folder / "list").write_text(version + "\n")
            with zipfile.ZipFile(folder / f"{version}.zip", "w") as archive:
                archive.writestr(f"{module}@{version}/go.mod", mod)
                archive.writestr(
                    f"{module}@{version}/nats.go", f"package nats\nfunc Value() int {{ return {value} }}\n",
                )
        download = json.loads(command(
            ["go", "mod", "download", "-json", f"{FORK}@v1.2.3"], cls.root, cls.env,
        ).stdout)
        cls.candidate = {
            "importpath": NATS, "required_version": "v1.0.0", "replacement_path": FORK,
            "replacement_version": "v1.2.3", "replacement_commit": "a" * 40,
            "candidate_tree": "b" * 40, "sum": download["Sum"],
            "go_mod_sum": download["GoModSum"],
        }
        cls.executables = {}
        for name in ("candidate", "upstream", "stdlib"):
            folder = cls.root / name
            folder.mkdir()
            mod = "module example.com/image-proof\n\ngo 1.24.0\n"
            body = 'package main\nfunc main() { panic("must not execute") }\n'
            if name != "stdlib":
                mod += f"require {NATS} v1.0.0\n"
                body = f'package main\nimport "{NATS}"\nfunc main() {{ panic(nats.Value()) }}\n'
            if name == "candidate":
                mod += f"replace {NATS} v1.0.0 => {FORK} v1.2.3\n"
            (folder / "go.mod").write_text(mod)
            (folder / "main.go").write_text(body)
            binary = folder / "program"
            cls.executables[name] = binary

    def executable(self, name):
        binary = self.executables[name]
        if not binary.exists():
            command(["go", "build", "-mod=mod", "-o", str(binary), "."], binary.parent, self.env)
        return binary

    @classmethod
    def tearDownClass(cls):
        cls.temp.cleanup()

    def setUp(self):
        self.case = tempfile.TemporaryDirectory(prefix="case.", dir=self.root)
        self.addCleanup(self.case.cleanup)
        self.folder = Path(self.case.name)

    def invoke(self, *argv, candidate=None):
        stdout, stderr = io.StringIO(), io.StringIO()
        with mock.patch.dict(os.environ, self.env, clear=True):
            with contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
                status = HELPER.main([
                    argv[0], "--candidate-json", json.dumps(candidate or self.candidate), *argv[1:],
                ])
        return status, stdout.getvalue(), stderr.getvalue()

    def inspect(self, transport, *arguments, candidate=None):
        out = self.folder / "evidence"
        with mock.patch.object(HELPER.subprocess, "run", side_effect=transport):
            status, stdout, stderr = self.invoke(
                "inspect", "--image", "fixture-image", "--out", str(out),
                *arguments, candidate=candidate,
            )
        return status, json.loads((out / "report.json").read_text()), stdout, stderr


class Stage(GoFixture):
    def checkout(self):
        source = self.folder / "checkout"
        source.mkdir()
        for module in ("packages/envoy", "packages/daemon", "packages/envoy/infra"):
            folder = source / module
            folder.mkdir(parents=True, exist_ok=True)
            (folder / "go.mod").write_text(
                f"module example.com/{module}\n\ngo 1.24.0\n\nrequire {NATS} v1.0.0\n",
            )
            (folder / "go.sum").write_text("")
        (source / "go.work").write_text(
            "go 1.24.0\nuse (\n ./packages/envoy\n ./packages/daemon\n ./packages/envoy/infra\n)\n",
        )
        (source / "go.work.sum").write_text("")
        (source / "Dockerfile").write_text("FROM scratch\nCOPY payload /payload\nCOPY build/context-input /context-input\n")
        (source / "payload").write_bytes(b"context input\n")
        (source / "payload").chmod(0o751)
        (source / "payload-link").symlink_to("payload")
        (source / "build").mkdir()
        (source / "build" / "context-input").write_bytes(b"source used by COPY\n")
        command(["git", "init", "--quiet"], source, self.env)
        command(["git", "add", "."], source, self.env)
        command([
            "git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com",
            "commit", "--quiet", "-m", "fixture",
        ], source, self.env)
        return source

    def test_stage_keeps_source_bytes_modes_links_and_recipes(self):
        source = self.checkout()
        before = tree_snapshot(source)
        destination, out = self.folder / "context", self.folder / "stage"
        status, _, stderr = self.invoke(
            "stage", "--source", str(source), "--dest", str(destination), "--out", str(out),
        )
        self.assertEqual(status, 0, stderr)
        self.assertEqual(tree_snapshot(source), before)
        self.assertFalse((destination / ".git").exists())
        self.assertEqual((destination / "Dockerfile").read_bytes(), (source / "Dockerfile").read_bytes())
        self.assertEqual((destination / "build" / "context-input").read_bytes(), b"source used by COPY\n")
        self.assertEqual(stat.S_IMODE((destination / "payload").stat().st_mode), 0o751)
        self.assertEqual(os.readlink(destination / "payload-link"), "payload")
        for module in ("packages/envoy", "packages/daemon", "packages/envoy/infra"):
            parsed = json.loads(command(["go", "mod", "edit", "-json"], destination / module, self.env).stdout)
            self.assertIn({"Old": {"Path": NATS, "Version": "v1.0.0"},
                           "New": {"Path": FORK, "Version": "v1.2.3"}}, parsed["Replace"])
            sums = (destination / module / "go.sum").read_text().splitlines()
            self.assertIn(f"{FORK} v1.2.3 {self.candidate['sum']}", sums)
            self.assertIn(f"{FORK} v1.2.3/go.mod {self.candidate['go_mod_sum']}", sums)
        report = json.loads((out / "report.json").read_text())
        self.assertEqual(report["source"]["tree"], command(
            ["git", "rev-parse", "HEAD^{tree}"], source, self.env,
        ).stdout.strip())

    def test_bad_download_sum_cannot_stage_or_modify_original_manifests(self):
        source = self.checkout()
        before = tree_snapshot(source)
        candidate = dict(self.candidate, sum="h1:" + "A" * 43 + "=")
        out = self.folder / "stage"
        status, _, _ = self.invoke(
            "stage", "--source", str(source), "--dest", str(self.folder / "context"),
            "--out", str(out), candidate=candidate,
        )
        self.assertEqual(status, 65)
        self.assertEqual(tree_snapshot(source), before)
        report = json.loads((out / "report.json").read_text())
        self.assertEqual(report["error"]["kind"], "source-selection-refusal")
        self.assertEqual(report["downloads"][0]["metadata"]["Sum"], self.candidate["sum"])

    def test_context_inside_source_is_refused_before_any_copy(self):
        source = self.checkout()
        before = tree_snapshot(source)
        status, _, _ = self.invoke(
            "stage", "--source", str(source), "--dest", str(source / "context"),
            "--out", str(self.folder / "stage"),
        )
        self.assertEqual(status, 64)
        self.assertEqual(tree_snapshot(source), before)


class DockerTransport:
    def __init__(self, binaries, fail=None):
        self.binaries = binaries
        self.fail = fail
        self.containers = {"unrelated-container": True}
        self.real_run = subprocess.run

    def __call__(self, argv, **kwargs):
        if argv[0] != "docker":
            return self.real_run(argv, **kwargs)
        output, status = b"", 0
        if argv[1:3] == ["image", "inspect"]:
            output = json.dumps([{"Id": IMAGE_ID, "RepoDigests": [], "Config": {}}]).encode()
        elif argv[1] == "create":
            Path(argv[argv.index("--cidfile") + 1]).write_text(CONTAINER_ID + "\n")
            self.containers[CONTAINER_ID] = True
            output = (CONTAINER_ID + "\n").encode()
            if self.fail == "create":
                status = 65
        elif argv[1] == "cp":
            image_path = argv[-2].split(":", 1)[1]
            if self.fail == "extract" or image_path not in self.binaries:
                status = 65
            else:
                shutil.copyfile(self.binaries[image_path], argv[-1])
        elif argv[1] == "rm":
            if self.fail == "cleanup":
                status = 65
            else:
                del self.containers[argv[-1]]
        else:
            raise AssertionError(f"image execution or unsupported Docker operation: {argv}")
        return subprocess.CompletedProcess(argv, status, stdout=output, stderr=b"transport fixture error" if status else b"")


class Inspector(GoFixture):
    def test_retains_real_non_nats_build_info_and_binary_hash(self):
        transport = DockerTransport({"/bin/product": self.executable("stdlib")})
        status, report, _, stderr = self.inspect(
            transport, "--binary", "/bin/product", "--no-sdk", "/bin/product",
        )
        self.assertEqual(status, 0, stderr)
        observed = report["binaries"][0]
        self.assertEqual(observed["nats"]["dependencies"], [])
        self.assertFalse(observed["nats"]["present"])
        self.assertEqual(observed["build_info"]["Path"], "example.com/image-proof")
        self.assertEqual(observed["sha256"], hashlib.sha256(self.executable("stdlib").read_bytes()).hexdigest())
        self.assertEqual((self.folder / "evidence/binaries/000/binary").read_bytes(), self.executable("stdlib").read_bytes())
        self.assertEqual(transport.containers, {"unrelated-container": True})

    def test_exact_observed_replacement_satisfies_required_sdk(self):
        transport = DockerTransport({"/bin/product": self.executable("candidate")})
        status, report, _, stderr = self.inspect(
            transport, "--binary", "/bin/product", "--require-sdk", "/bin/product",
        )
        self.assertEqual(status, 0, stderr)
        dependency = report["binaries"][0]["nats"]["dependencies"][0]
        self.assertEqual(dependency["Path"], NATS)
        self.assertEqual(dependency["Version"], "v1.0.0")
        self.assertEqual(dependency["Replace"]["Path"], FORK)
        self.assertEqual(dependency["Replace"]["Sum"], self.candidate["sum"])

    def test_unreplaced_real_dependency_is_not_a_setup_negative(self):
        transport = DockerTransport({"/bin/product": self.executable("upstream")})
        status, report, _, _ = self.inspect(transport, "--binary", "/bin/product")
        self.assertEqual(status, 65)
        self.assertEqual(report["error"]["kind"], "source-selection-refusal")
        dependency = report["binaries"][0]["nats"]["dependencies"][0]
        self.assertEqual(dependency["Version"], "v1.0.0")
        self.assertIsNone(dependency.get("Replace"))
        self.assertEqual(transport.containers, {"unrelated-container": True})

    def test_each_replacement_binding_is_enforced_on_observed_build_info(self):
        for field, wrong in (("replacement_path", "github.com/example/other"),
                             ("replacement_version", "v1.2.4"),
                             ("required_version", "v1.0.1"),
                             ("sum", "h1:" + "A" * 43 + "=")):
            with self.subTest(field=field):
                out = self.folder / "evidence"
                if out.exists():
                    shutil.rmtree(out)
                transport = DockerTransport({"/bin/product": self.executable("candidate")})
                status, report, _, _ = self.inspect(
                    transport, "--binary", "/bin/product", candidate=dict(self.candidate, **{field: wrong}),
                )
                self.assertEqual(status, 65)
                self.assertEqual(report["error"]["kind"], "source-selection-refusal")
                self.assertEqual(report["binaries"][0]["nats"]["dependencies"][0]["Replace"]["Version"], "v1.2.3")

    def test_sdk_presence_policies_refuse_both_wrong_branches(self):
        for binary, flag in (("stdlib", "--require-sdk"), ("candidate", "--no-sdk")):
            with self.subTest(binary=binary):
                out = self.folder / "evidence"
                if out.exists():
                    shutil.rmtree(out)
                transport = DockerTransport({"/bin/product": self.executable(binary)})
                status, report, _, _ = self.inspect(
                    transport, "--binary", "/bin/product", flag, "/bin/product",
                )
                self.assertEqual(status, 65)
                self.assertEqual(report["error"]["kind"], "source-selection-refusal")

    def test_extract_exit65_is_setup_error_and_cleans_only_own_container(self):
        transport = DockerTransport({}, fail="extract")
        status, report, _, _ = self.inspect(transport, "--binary", "/bin/missing")
        self.assertEqual(status, 1)
        self.assertEqual(report["error"]["kind"], "command-error")
        self.assertEqual(transport.containers, {"unrelated-container": True})

    def test_create_failure_after_recording_id_still_cleans_own_container(self):
        transport = DockerTransport({}, fail="create")
        status, report, _, _ = self.inspect(transport, "--binary", "/bin/product")
        self.assertEqual(status, 1)
        self.assertEqual(report["error"]["kind"], "command-error")
        self.assertEqual(transport.containers, {"unrelated-container": True})

    def test_later_extraction_failure_overrides_earlier_source_refusal(self):
        transport = DockerTransport({"/bin/upstream": self.executable("upstream")})
        status, report, _, _ = self.inspect(
            transport, "--binary", "/bin/upstream", "--binary", "/bin/missing",
        )
        self.assertEqual(status, 1)
        self.assertEqual(report["error"]["kind"], "command-error")
        self.assertEqual(report["binaries"][0]["nats"]["dependencies"][0]["Version"], "v1.0.0")
        self.assertEqual(transport.containers, {"unrelated-container": True})

    def test_unreadable_build_info_is_not_a_source_negative(self):
        invalid = self.folder / "not-go"
        invalid.write_bytes(b"not a Go executable\n")
        transport = DockerTransport({"/bin/product": invalid})
        status, report, _, _ = self.inspect(transport, "--binary", "/bin/product")
        self.assertEqual(status, 1)
        self.assertNotEqual(report["error"]["kind"], "source-selection-refusal")
        self.assertTrue((self.folder / "evidence/binaries/000/build-info.stderr").exists())
        self.assertEqual(transport.containers, {"unrelated-container": True})

    def test_cleanup_exit65_overrides_source_refusal(self):
        transport = DockerTransport({"/bin/product": self.executable("upstream")}, fail="cleanup")
        status, report, _, _ = self.inspect(transport, "--binary", "/bin/product")
        self.assertEqual(status, 1)
        self.assertEqual(report["error"]["kind"], "cleanup-error")
        self.assertEqual(report["binaries"][0]["nats"]["dependencies"][0]["Version"], "v1.0.0")


if __name__ == "__main__":
    unittest.main(verbosity=2)

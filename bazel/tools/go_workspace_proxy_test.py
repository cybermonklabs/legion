"""Real Go checksum and offline-runtime boundaries, using a tiny local proxy.

Run: python3 -B -m unittest discover -s bazel/tools -p go_workspace_proxy_test.py -v
GO_WORKSPACE_TEST_GO may name an SDK's go binary (or its Bazel runfile path).
"""

import http.server
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import threading
import unittest
import zipfile

import go_workspace_proxy as proxy


HERE = Path(__file__).resolve().parent
MEMBERS = ("packages/daemon", "packages/envoy", "packages/envoy/infra", "tools")


def write(path, text):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text, encoding="utf-8")


def snapshot(root):
    return {path.relative_to(root).as_posix(): path.read_bytes() for path in root.rglob("*") if path.is_file()}


class GoWorkspaceProxyTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.root = Path(tempfile.mkdtemp(prefix="go-workspace-proxy-"))
        cls.addClassCleanup(proxy.remove_scratch, cls.root)
        go = os.environ.get("GO_WORKSPACE_TEST_GO") or shutil.which("go")
        if not go:
            raise RuntimeError("the behavior fixture requires a real Go SDK")
        cls.go = Path(go)
        if not cls.go.is_absolute():
            cls.go = Path(os.environ["TEST_SRCDIR"]) / cls.go
        cls.go = cls.go.resolve()
        cls.upstream = cls.root / "upstream"
        # The older dep go.mod is needed to load other's unpruned graph, even
        # though dep v1.1.0 is the version selected for the workspace.
        for name, version, directives in (
            ("dep", "v1.0.0", "go 1.16\n"),
            ("dep", "v1.1.0", "go 1.21\n"),
            ("other", "v1.0.0", "go 1.16\n\nrequire example.com/dep v1.0.0\n"),
        ):
            module = f"example.com/{name}"
            at = cls.upstream / module / "@v"
            mod = f"module {module}\n\n{directives}"
            write(at / f"{version}.mod", mod)
            write(at / f"{version}.info", json.dumps({"Version": version, "Time": "2026-01-01T00:00:00Z"}))
            with zipfile.ZipFile(at / f"{version}.zip", "w") as archive:
                archive.writestr(f"{module}@{version}/go.mod", mod)
                archive.writestr(f"{module}@{version}/{name}.go", f'package {name}\nconst Value = "{name}"\n')
        cls.seed = cls.root / "seed"
        write(cls.seed / "go.work", "go 1.21\n\nuse (\n" + "".join(f"./{member}\n" for member in MEMBERS) + ")\n")
        for member, name, requirements, replacement in (
            (MEMBERS[0], "daemon", "example.com/dep v1.1.0\nexample.com/other v1.0.0\nexample.com/envoy v0.0.0", "../envoy"),
            (MEMBERS[1], "envoy", "", ""),
            (MEMBERS[2], "infra", "example.com/envoy v0.0.0", "../"),
            (MEMBERS[3], "tools", "example.com/envoy v0.0.0", "../packages/envoy"),
        ):
            mod = f"module example.com/{name}\n\ngo 1.21\n"
            if requirements:
                mod += f"\nrequire (\n{requirements}\n)\n"
            if replacement:
                mod += f"\nreplace example.com/envoy => {replacement}\n"
            write(cls.seed / member / "go.mod", mod)
            write(cls.seed / member / "go.sum", "")
        write(cls.seed / MEMBERS[1] / "envoy.go", 'package envoy\nconst Value = "envoy"\n')
        write(cls.seed / MEMBERS[0] / "cmd" / "main.go", 'package main\nimport ("example.com/dep"; "example.com/envoy")\nfunc main() { println(dep.Value + envoy.Value) }\n')
        write(cls.seed / MEMBERS[0] / "cmd" / "main_test.go",
              'package main\nimport ("testing"; "example.com/dep"; "example.com/envoy")\n'
              'func TestModuleBytes(t *testing.T) { if dep.Value + envoy.Value != "depenvoy" { t.Fatal("wrong module bytes") } }\n')
        env = proxy.go_environment(cls.go)
        cls.ambient = cls.root / "ambient"
        env.update(GOWORK=str(cls.seed / "go.work"), GOPROXY=cls.upstream.as_uri(),
                   GOMODCACHE=str(cls.ambient), GOCACHE=str(cls.root / "seed-buildcache"),
                   GOPATH=str(cls.root / "seed-gopath"))
        subprocess.run([str(cls.go), "mod", "download", "all"], cwd=cls.seed, env=env, check=True, capture_output=True)
        # If either phase incorrectly trusts this ambient extracted cache, the
        # build below prints poison rather than the declared module's bytes.
        poison = cls.ambient / "example.com/dep@v1.1.0/dep.go"
        poison.chmod(0o600)
        poison.write_text('package dep\nconst Value = "poison"\n', encoding="utf-8")
        cls.cache = cls.root / "buildcache"
        cls.cache.mkdir()

    def setUp(self):
        self.case = Path(tempfile.mkdtemp(prefix="case-", dir=self.root))
        self.workspace = self.case / "workspace"
        self.up = self.case / "upstream"
        shutil.copytree(self.seed, self.workspace)
        shutil.copytree(self.upstream, self.up)
        self.output = self.case / "proxy"
        self.env = dict(os.environ, GOMODCACHE=str(self.ambient), GOCACHE=str(self.cache))
        # This env file would break real Go builds if the wrapper read it.
        # Remove any process override so it cannot hide the file's setting.
        self.env.pop("GOEXPERIMENT", None)
        write(self.case / "untrusted-go-env", "GOEXPERIMENT=legion_invalid_experiment\n")

    def materialize(self, success=True):
        before = snapshot(self.workspace)
        result = subprocess.run(
            [sys.executable, "-B", str(HERE / "go_workspace_proxy.py"), "materialize", "--go", str(self.go),
             "--workspace", str(self.workspace), "--output", str(self.output), "--goproxy", self.up.as_uri()],
            env=self.env, capture_output=True, text=True, timeout=120,
        )
        self.assertEqual(snapshot(self.workspace), before, "materialization changed the source workspace")
        if success:
            self.assertEqual(result.returncode, 0, result.stderr)
        else:
            self.assertNotEqual(result.returncode, 0, result.stdout)
            self.assertFalse(self.output.exists(), "published an unverified closure")
        return result

    def test_complete_proxy_is_deterministic_and_keeps_unselected_mod(self):
        self.materialize()
        first = snapshot(self.output)
        self.assertIn("example.com/dep/@v/v1.1.0.zip", first)
        self.assertIn("example.com/dep/@v/v1.0.0.mod", first)
        self.assertNotIn("example.com/dep/@v/v1.0.0.zip", first)
        self.assertEqual(sorted(first), sorted(["ROOT"] + self.output.joinpath("ROOT").read_text().splitlines()))
        for name in first:
            self.assertTrue(name == "ROOT" or ("/@v/" in name and Path(name).suffix in (".info", ".mod", ".zip")), name)
        self.output = self.case / "proxy-again"
        self.materialize()
        self.assertEqual(snapshot(self.output), first)

    def test_missing_or_changed_committed_hash_refuses_publication(self):
        sums = self.workspace / "go.work.sum"
        original = sums.read_text()
        for key in ("example.com/dep v1.1.0 ", "example.com/dep v1.0.0/go.mod "):
            line = next(line for line in original.splitlines(keepends=True) if line.startswith(key))
            for changed in ("", key + "h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\n"):
                with self.subTest(key=key, changed=bool(changed)):
                    sums.write_text(original.replace(line, changed))
                    result = self.materialize(success=False)
                    self.assertIn("missing checksums" if not changed else "checksum mismatch", result.stderr)
        sums.write_text(original)

    def test_tampered_zip_or_unselected_mod_refuses_publication(self):
        for name in ("v1.1.0.zip", "v1.0.0.mod"):
            with self.subTest(name=name):
                path = self.up / "example.com/dep/@v" / name
                original = path.read_bytes()
                if name.endswith(".zip"):
                    with zipfile.ZipFile(path, "w") as archive:
                        archive.writestr("example.com/dep@v1.1.0/go.mod", "module example.com/dep\n\ngo 1.21\n")
                        archive.writestr("example.com/dep@v1.1.0/dep.go", 'package dep\nconst Value = "changed"\n')
                else:
                    path.write_bytes(original + b"// changed\n")
                result = self.materialize(success=False)
                self.assertIn("checksum mismatch", result.stderr)
                path.write_bytes(original)

    def runtime(self, checkout, *args, **overrides):
        runfiles = self.case / "runfiles"
        runfiles.mkdir(exist_ok=True)
        if not (runfiles / "go").exists():
            (runfiles / "go").symlink_to(self.go)
            (runfiles / "proxy").symlink_to(self.output, target_is_directory=True)
        tmp = self.case / "test-tmp"
        tmp.mkdir(exist_ok=True)
        env = dict(self.env, TEST_SRCDIR=str(runfiles), TEST_TMPDIR=str(tmp), LEGION_TOOL_PATH="go",
                   LEGION_TOOL_DIRS="LEGION_GO_WORKSPACE_PROXY", LEGION_GO_WORKSPACE_PROXY="proxy/ROOT",
                   GOWORK=str(self.seed / "go.work"), GOENV=str(self.case / "untrusted-go-env"),
                   GOTOOLCHAIN="auto", GOPROXY="https://invalid.example,direct", GOPRIVATE="*", GONOPROXY="*")
        env.update(overrides)
        env["LEGION_WRAPPED_TEST"] = "go"
        return subprocess.run(["bash", str(HERE / "with-tools.sh"), *args[1:]], cwd=checkout, env=env,
                              capture_output=True, text=True, timeout=120)

    def test_offline_build_uses_copied_workspace_overlay_and_fresh_module_cache(self):
        self.materialize()
        copied = self.case / "copied"
        shutil.copytree(self.workspace, copied)
        before = snapshot(copied)
        main = copied / MEMBERS[0] / "cmd/main.go"
        replacement = self.case / "main.go"
        write(replacement, main.read_text().replace("dep.Value + envoy.Value", 'dep.Value + envoy.Value + "overlay"'))
        overlay = self.case / "overlay.json"
        write(overlay, json.dumps({"Replace": {str(main): str(replacement)}}))
        binary = self.case / "native-command"
        # Control: the same Go command fails if it reads the untrusted env file.
        unwrapped = subprocess.run([str(self.go), "list", "./cmd"], cwd=copied / MEMBERS[0],
                                   env=dict(self.env, GOENV=str(self.case / "untrusted-go-env"),
                                            GOROOT=str(self.go.parent.parent), GOTOOLCHAIN="local"),
                                   capture_output=True, text=True, timeout=120)
        self.assertNotEqual(unwrapped.returncode, 0, unwrapped.stdout)
        self.assertIn("legion_invalid_experiment", unwrapped.stderr)
        result = self.runtime(copied / MEMBERS[0], "go", "build", "-overlay", str(overlay), "-o", str(binary), "./cmd")
        self.assertEqual(result.returncode, 0, result.stderr)
        ran = subprocess.run([str(binary)], check=True, capture_output=True, text=True)
        self.assertEqual(ran.stderr.strip(), "depenvoyoverlay")
        result = self.runtime(copied, "go", "list", "-m", "all")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("example.com/dep v1.1.0", result.stdout)
        result = self.runtime(copied / MEMBERS[0], "go", "test", "-overlay", str(overlay), "./cmd")
        self.assertEqual(result.returncode, 0, result.stderr)
        result = self.runtime(copied, "go", "env", "GOWORK", "GOCACHE", "GOMODCACHE", "GOTOOLCHAIN", "GOPROXY", "GONOPROXY")
        self.assertEqual(result.returncode, 0, result.stderr)
        values = result.stdout.splitlines()
        self.assertEqual(values[0], str(copied / "go.work"))
        self.assertEqual(values[1], str(self.cache))
        self.assertTrue(values[2].startswith(str(self.case / "test-tmp") + "/"))
        self.assertEqual(values[3:], ["local", f"file://{self.case / 'runfiles/proxy'}", ""])
        self.assertEqual(snapshot(copied), before)

    def test_absent_module_cannot_use_inherited_network_or_direct_fallback(self):
        self.materialize()
        requests = []

        class Refuse(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                requests.append(self.path)
                self.send_error(502)

            def do_CONNECT(self):
                requests.append(self.path)
                self.send_error(502)

            def log_message(self, *_args):
                pass

        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Refuse)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            network = f"http://127.0.0.1:{server.server_port}"
            result = self.runtime(self.workspace, "go", "mod", "download", "example.com/absent@v1.0.0",
                                  GOPROXY=network + ",direct", HTTP_PROXY=network, HTTPS_PROXY=network, NO_PROXY="")
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("example.com/absent/@v/v1.0.0", result.stderr)
            self.assertIn(str(self.case / "runfiles/proxy"), result.stderr)
            self.assertEqual(requests, [])
        finally:
            server.shutdown()
            server.server_close()
            thread.join()


if __name__ == "__main__":
    unittest.main()

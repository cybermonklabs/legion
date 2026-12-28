"""The nats-hub image (//bazel/images/nats-hub) runs the nats-server release the Go modules link.

The test reads the image's OCI layout and the stock base's, with no Docker: it takes the file the
image's entrypoint runs, /usr/local/bin/nats-server, from the image's layers, runs it on loopback,
and holds the server's announced version and git commit to the release that
packages/envoy/go.mod, packages/envoy/infra/go.mod and packages/daemon/go.mod link: the commit that
their replace of nats-server names or, where none of them has one, the commit of the NATS release
they require (NATS_SERVER_RELEASE_COMMITS of bazel/go/nats_server_stamp.bzl). It also holds
testnats.HubImage to the digest of the index that this tree builds for main to publish
(//bazel/images/nats-hub:index). The image keeps the base's entrypoint, command, user, environment
and ports, so the hub's chart and the tests that start the stock image run it the same way.
"""

import json
import os
import re
import shutil
import socket
import subprocess
import tarfile
import tempfile
import time
import unittest
import urllib.request

SERVER_PATH = "usr/local/bin/nats-server"
MODULE = "github.com/nats-io/nats-server/v2"
GO_MODS = ["packages/envoy/go.mod", "packages/envoy/infra/go.mod", "packages/daemon/go.mod"]
STAMP_FILE = "bazel/go/nats_server_stamp.bzl"
HUB_IMAGE_FILE = "packages/envoy/internal/testnats/nats.go"
RUN_FIELDS = ["Entrypoint", "Cmd", "User", "WorkingDir", "Env", "ExposedPorts", "Volumes", "StopSignal"]


def runfile(variable: str) -> str:
    """The runfiles path the target's env gives in `variable`, as $(rlocationpath) wrote it."""
    return os.path.join(os.environ["TEST_SRCDIR"], os.environ[variable])


class Layout:
    """One image of an OCI image layout: its config and its layers, bottom first."""

    def __init__(self, path: str):
        self.path = path
        index = self.json_file(os.path.join(path, "index.json"))
        manifests = index["manifests"]
        if len(manifests) != 1:
            raise AssertionError(f"{path}/index.json names {len(manifests)} manifests, want 1")
        manifest = self.blob_json(manifests[0]["digest"])
        self.config = self.blob_json(manifest["config"]["digest"])
        self.layers = [self.blob(layer["digest"]) for layer in manifest["layers"]]

    @staticmethod
    def json_file(path: str) -> dict:
        with open(path, encoding="utf-8") as f:
            return json.load(f)

    def blob(self, digest: str) -> str:
        algorithm, hex_digest = digest.split(":", 1)
        return os.path.join(self.path, "blobs", algorithm, hex_digest)

    def blob_json(self, digest: str) -> dict:
        return self.json_file(self.blob(digest))

    def top_entry(self, name: str) -> tuple[str, tarfile.TarInfo]:
        """The layer and entry that a container sees at `name`: the last layer holding it."""
        found = None
        parent, base = os.path.split(name)
        whiteout = os.path.join(parent, ".wh." + base)
        for layer in self.layers:
            with tarfile.open(layer, mode="r:*") as tar:
                for member in tar.getmembers():
                    entry = member.name.removeprefix("./").lstrip("/")
                    if entry == name:
                        found = (layer, member)
                    elif entry == whiteout:
                        found = None
        if found is None:
            raise AssertionError(f"no layer of {self.path} holds /{name}")
        return found

    def extract(self, name: str, out: str) -> tarfile.TarInfo:
        """Write the file a container sees at `name` to `out`, and return its entry."""
        layer, member = self.top_entry(name)
        if not member.isfile():
            raise AssertionError(f"/{name} of {self.path} is no regular file (type {member.type!r})")
        with tarfile.open(layer, mode="r:*") as tar, tar.extractfile(member) as src, open(out, "wb") as dst:
            shutil.copyfileobj(src, dst)
        os.chmod(out, 0o755)
        return member


def go_mod_json(path: str) -> dict:
    """The go.mod at `path` as Go's own parser reads it."""
    edit = subprocess.run(
        ["go", "mod", "edit", "-json", path],
        check=True,
        stdout=subprocess.PIPE,
        text=True,
        env=os.environ | {"GOENV": "off", "GOFLAGS": "", "GOTOOLCHAIN": "local", "GOWORK": "off"},
    )
    return json.loads(edit.stdout)


def release_commit(stamp_file: str, release: str) -> str:
    """The commit of the NATS release's tag, as NATS_SERVER_RELEASE_COMMITS of the stamp's file records it."""
    row = re.search(rf'"{re.escape(release)}": "([0-9a-f]{{40}})"', stamp_file)
    if row is None:
        raise AssertionError(f"NATS_SERVER_RELEASE_COMMITS of {STAMP_FILE} holds no commit of nats-server {release}")
    return row[1]


def linked_release(go_mods: dict[str, dict], stamp_file: str) -> tuple[str, str, str]:
    """The version, commit and source repository of the nats-server that every go.mod links, which
    must agree across them, so a replace in only some of them is refused."""
    linked = {}
    for name, go_mod in go_mods.items():
        requires = [r["Version"] for r in go_mod.get("Require") or [] if r["Path"] == MODULE]
        replaces = [r for r in go_mod.get("Replace") or [] if r["Old"]["Path"] == MODULE]
        if len(requires) != 1 or len(replaces) > 1 or any(r["Old"].get("Version") for r in replaces):
            raise AssertionError(f"{name}: want one require and at most one replace, of every version, of {MODULE}, got {requires} and {replaces}")
        if replaces:
            module, version = replaces[0]["New"]["Path"], replaces[0]["New"].get("Version", "")
            pseudo = re.fullmatch(r"v\S+[-.]\d{14}-([0-9a-f]{12})", version)
            if pseudo is None:
                raise AssertionError(f"{name} replaces {MODULE} with {module} {version}, which names no commit")
            commit = pseudo[1]
        else:
            module, commit = MODULE, release_commit(stamp_file, requires[0])
        linked[name] = (requires[0].removeprefix("v"), commit, "https://" + module.removesuffix("/v2"))
    if len(set(linked.values())) != 1:
        raise AssertionError(f"the go.mod files link different nats-servers: {linked}")
    return next(iter(linked.values()))


def checkout_stamp_file() -> str:
    with open(runfile_of_main(STAMP_FILE), encoding="utf-8") as f:
        return f.read()


def replaced_release() -> tuple[str, str, str]:
    """linked_release of this checkout's go.mod files."""
    return linked_release({name: go_mod_json(runfile_of_main(name)) for name in GO_MODS}, checkout_stamp_file())


def runfile_of_main(path: str) -> str:
    return os.path.join(os.environ["TEST_SRCDIR"], "_main", path)


def free_port() -> int:
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


class LinkedReleaseTest(unittest.TestCase):
    """The release the image is held to at the heads a move of the go.mod files would make."""

    CUT = f"replace {MODULE} => github.com/sjawhar/nats-server/v2 v2.0.0-20261221025907-9e6ca93e0c1f"

    def linked(self, *replaces: str) -> tuple[str, str, str]:
        go_mods = {}
        for name, replace in zip(GO_MODS, replaces, strict=True):
            with tempfile.NamedTemporaryFile("w", suffix=".mod", dir=os.environ.get("TEST_TMPDIR")) as f:
                f.write(f"module example.com/m\n\ngo 1.27\n\nrequire {MODULE} v2.15.4\n\n{replace}\n")
                f.flush()
                go_mods[name] = go_mod_json(f.name)
        return linked_release(go_mods, checkout_stamp_file())

    def test_a_replace_in_each_module_links_the_commit_it_names(self):
        self.assertEqual(
            self.linked(self.CUT, self.CUT, f"replace (\n\t{self.CUT.removeprefix('replace ')}\n)"),
            ("2.15.4", "9e6ca93e0c1f", "https://github.com/sjawhar/nats-server"),
        )

    def test_no_replace_links_the_required_release_at_its_own_commit(self):
        self.assertEqual(
            self.linked("", "", ""),
            ("2.15.4", "0045630c9d65e23d6173642b071d4c5d78d0de87", "https://github.com/nats-io/nats-server"),
        )

    def test_a_replace_in_only_some_modules_is_refused(self):
        for replaces in [("", self.CUT, self.CUT), (self.CUT, "", self.CUT), (self.CUT, self.CUT, "")]:
            with self.subTest(replaces=replaces), self.assertRaisesRegex(AssertionError, "link different nats-servers"):
                self.linked(*replaces)


class NatsHubImageTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.image = Layout(runfile("NATS_HUB_IMAGE"))
        cls.base = Layout(runfile("NATS_HUB_BASE"))
        cls.version, cls.commit, cls.source = replaced_release()
        cls.tmp = tempfile.mkdtemp(dir=os.environ.get("TEST_TMPDIR"))
        cls.server = os.path.join(cls.tmp, "nats-server")
        cls.entry = cls.image.extract(SERVER_PATH, cls.server)

    def test_the_server_announces_the_release_the_modules_replace_nats_server_with(self):
        version = subprocess.run([self.server, "--version"], check=True, capture_output=True, text=True).stdout.strip()
        self.assertEqual(version, f"nats-server: v{self.version}")
        port, monitor = free_port(), free_port()
        store = os.path.join(self.tmp, "jetstream")
        proc = subprocess.Popen(
            [self.server, "-js", "-sd", store, "-a", "127.0.0.1", "-p", str(port), "-m", str(monitor)],
            stdout=subprocess.DEVNULL,
            stderr=subprocess.STDOUT,
        )
        try:
            varz = None
            deadline = time.monotonic() + 20
            while varz is None:
                try:
                    with urllib.request.urlopen(f"http://127.0.0.1:{monitor}/varz", timeout=2) as response:
                        varz = json.load(response)
                except OSError:
                    if proc.poll() is not None or time.monotonic() > deadline:
                        raise
                    time.sleep(0.2)
        finally:
            proc.terminate()
            proc.wait(timeout=10)
        print(f"/varz: version {varz.get('version')}, git_commit {varz.get('git_commit')}, go {varz.get('go')}")
        self.assertEqual(varz.get("version"), self.version)
        self.assertEqual(
            varz.get("git_commit"),
            self.commit[:7],
            f"/{SERVER_PATH} of the image announces git commit {varz.get('git_commit')!r}; the go.mod files link "
            f"{MODULE} at {self.commit}",
        )

    def test_hub_image_names_the_index_this_tree_builds(self):
        with open(runfile_of_main(HUB_IMAGE_FILE), encoding="utf-8") as f:
            [named] = re.findall(r'^const HubImage = "(.+)"$', f.read(), re.MULTILINE)
        [index] = Layout.json_file(os.path.join(runfile("NATS_HUB_INDEX"), "index.json"))["manifests"]
        self.assertEqual(
            named.partition("@")[2],
            index["digest"],
            f"HubImage of {HUB_IMAGE_FILE} is {named}, and //bazel/images/nats-hub:index is {index['digest']}: name that digest",
        )

    def test_the_image_runs_as_the_stock_image_runs(self):
        for field in RUN_FIELDS:
            self.assertEqual(self.image.config["config"].get(field), self.base.config["config"].get(field), field)
        self.assertEqual(self.image.config.get("architecture"), self.base.config.get("architecture"))
        self.assertEqual(self.image.config.get("os"), self.base.config.get("os"))

    def test_the_server_replaces_the_stock_server_at_its_path(self):
        _, stock = self.base.top_entry(SERVER_PATH)
        self.assertEqual((self.entry.mode, self.entry.uid, self.entry.gid), (stock.mode, stock.uid, stock.gid))
        self.assertEqual(len(self.image.layers), len(self.base.layers) + 1, "the image is the base and one layer")

    def test_the_labels_name_the_fork_release(self):
        labels = self.image.config["config"].get("Labels") or {}
        self.assertEqual(labels.get("org.opencontainers.image.source"), self.source)
        self.assertTrue(labels.get("org.opencontainers.image.revision", "").startswith(self.commit), labels)
        self.assertEqual(labels.get("org.opencontainers.image.version"), self.version)


if __name__ == "__main__":
    unittest.main()

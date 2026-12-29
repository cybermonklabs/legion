import json
import os
import shutil
import socket
import subprocess
import tarfile
import tempfile
import time
import unittest
import urllib.request

SERVER_PATH = "usr/local/bin/nats-server"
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


def free_port() -> int:
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


class NatsHubImageTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.image = Layout(runfile("NATS_HUB_IMAGE"))
        cls.base = Layout(runfile("NATS_HUB_BASE"))
        cls.labels = cls.image.config["config"]["Labels"]
        cls.version = cls.labels["org.opencontainers.image.version"]
        cls.commit = cls.labels["org.opencontainers.image.revision"]
        cls.tmp = tempfile.mkdtemp(dir=os.environ.get("TEST_TMPDIR"))
        cls.server = os.path.join(cls.tmp, "nats-server")
        cls.entry = cls.image.extract(SERVER_PATH, cls.server)

    def test_the_server_announces_the_pinned_fork_release(self):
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
            f"/{SERVER_PATH} announces git commit {varz.get('git_commit')!r}; the image pins {self.commit}",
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
        self.assertEqual(self.labels.get("org.opencontainers.image.source"), "https://github.com/sjawhar/nats-server")
        self.assertRegex(self.commit, r"\A[0-9a-f]{40}\Z")
        self.assertRegex(self.version, r"\A[0-9]+\.[0-9]+\.[0-9]+\Z")


if __name__ == "__main__":
    unittest.main()

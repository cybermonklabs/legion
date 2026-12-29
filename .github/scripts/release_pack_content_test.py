import atexit
import fcntl
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


SCRIPTS = Path(__file__).resolve().parent
CHECKOUT = SCRIPTS.parent.parent

PACK_SCRIPT = SCRIPTS / "release-pack-decision.sh"


def _file_hash(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


# (family, package_dir relative to repo root, npm name, pre_build script or None)
FAMILIES = [
    ("pi_envoy", "packages/pi-envoy", "@sjawhar/pi-envoy", None),
    ("pi_legion", "packages/pi-legion", "@sjawhar/pi-legion", None),
    ("pi_dispatch", "plugins/pi-dispatch", "@sjawhar/pi-dispatch", None),
    ("claude_envoy", "packages/claude-envoy", "@sjawhar/claude-envoy",
     ".github/scripts/release-pack-prebuild-claude.sh"),
    ("codex_envoy", "packages/claude-envoy/codex", "@sjawhar/codex-envoy",
     ".github/scripts/release-pack-prebuild-codex.sh"),
    ("pi_cipher", "plugins/pi-cipher", "@sjawhar/pi-cipher", None),
    ("claude_code_cipher", "plugins/claude-code-cipher", "@sjawhar/claude-code-cipher", None),
    ("codex_cipher", "plugins/codex-cipher", "@sjawhar/codex-cipher", None),
]

# Five mutations and the families whose pack changes for each.
MUTATIONS = [
    {
        "label": "dispatch-http.ts (DispatchClient via DISPATCH_URL_SETTING constant)",
        "file": "packages/envoy-client/src/dispatch-http.ts",
        "sed": r's/const DISPATCH_URL_SETTING = "the configured Dispatch URL"/const DISPATCH_URL_SETTING = "the configured Dispatch URL endpoint"/',
        "expected_changed": {"pi_envoy", "pi_legion", "pi_dispatch", "claude_envoy", "codex_envoy"},
    },
    {
        "label": "card-age.ts (shipped module in pi-envoy/src)",
        "file": "packages/pi-envoy/src/card-age.ts",
        "sed": r's/export const CARD_DELIVERED_ENTRY = "envoy-card-delivered"/export const CARD_DELIVERED_ENTRY = "envoy-card-delivered-MUTATED"/',
        "expected_changed": {"pi_envoy"},
    },
    {
        "label": "legion-phase-ops.ts (Legion module in pi-shared/src)",
        "file": "packages/pi-shared/src/legion-phase-ops.ts",
        "sed": r"s/return grantId;/return String(grantId);/",
        "expected_changed": {"pi_legion", "claude_envoy", "codex_envoy"},
    },
    {
        "label": "legion-phase-ops.test.ts (test file beside module)",
        "file": "packages/pi-shared/src/legion-phase-ops.test.ts",
        "sed": r"$ a\// test-only mutation marker",
        "expected_changed": set(),
    },
    {
        "label": "agent-secrets SKILL.md (shipped skill in all cipher and envoy families)",
        "file": "skills/agent-secrets/SKILL.md",
        "sed": r"$ a\<!-- cipher mutation marker -->",
        "expected_changed": {"pi_envoy", "claude_envoy", "codex_envoy", "pi_cipher", "claude_code_cipher", "codex_cipher"},
    },
]

_STAGE_DIRS = [
    ".github",
    "packages/cipher-client",
    "packages/claude-envoy",
    "packages/contracts",
    "packages/envoy-client",
    "packages/pi-envoy",
    "packages/pi-legion",
    "packages/pi-shared",
    "plugins/claude-code-cipher",
    "plugins/codex-cipher",
    "plugins/pi-cipher",
    "plugins/pi-dispatch",
    "scripts",
    "skills",
]

# Only these root-level files are copied into the staging tree.
_ROOT_ALLOW = frozenset({"package.json", "bun.lock", ".bun-version"})

# ---- Module-level shared staging ----
# Built once per module load, reused by every test class in the same process.
# Across separate Bazel test targets (each a distinct Python process), the
# working copy and baselines are shared through a cache directory keyed by
# the PACK_SCRIPT hash.  An advisory lock serialises the first build;
# subsequent processes find the cache ready.

_stage = {"tmpdir": None, "work": None, "baselines": None}


def _cache_root():
    """Return a stable directory for caching staging artifacts across targets."""
    # Bazel's TEST_TMPDIR is per-target; its parent is shared among no-sandbox
    # targets in the same invocation.  Fall back to the system temp dir.
    test_tmpdir = os.environ.get("TEST_TMPDIR", "")
    if test_tmpdir:
        parent = Path(test_tmpdir).parent
    else:
        parent = Path(tempfile.gettempdir())
    key = hashlib.sha256(PACK_SCRIPT.read_bytes()).hexdigest()[:16]
    return parent / f"pack-content-cache-{key}"


def _stage_node_modules(source_nm, dest_nm, bun_cache=None):
    """Re-create a node_modules directory with private symlinks."""
    dest_nm.mkdir(parents=True, exist_ok=True)
    for entry in source_nm.iterdir():
        name = entry.name
        dest = dest_nm / name
        if name == ".bun" and bun_cache is not None:
            dest.symlink_to(bun_cache)
        elif entry.is_symlink():
            dest.symlink_to(os.readlink(entry))
        elif entry.is_dir():
            dest.mkdir(exist_ok=True)
            for child in entry.iterdir():
                if child.is_symlink():
                    (dest / child.name).symlink_to(os.readlink(child))


def _stage_working_copy(tmpdir_path):
    """Create a private working copy of the checkout."""
    work = Path(tmpdir_path) / "work"
    work.mkdir()

    package_tops = {str(CHECKOUT / d) for d in _STAGE_DIRS
                    if d.startswith("packages/") or d.startswith("plugins/")}

    def _copy_ignore(directory, contents):
        ignored = set()
        if "node_modules" in contents:
            ignored.add("node_modules")
        if str(directory) in package_tops:
            for name in ("dist", "legion"):
                if name in contents:
                    ignored.add(name)
        return ignored

    for name in _ROOT_ALLOW:
        src = CHECKOUT / name
        if src.is_file():
            shutil.copy2(src, work / name)

    for d in _STAGE_DIRS:
        shutil.copytree(
            CHECKOUT / d, work / d,
            symlinks=True, ignore=_copy_ignore,
        )

    pkg_data = json.loads((work / "package.json").read_text())
    for ws in pkg_data.get("workspaces", []):
        ws_dir = work / ws
        if not ws_dir.exists():
            ws_dir.mkdir(parents=True, exist_ok=True)
            orig = CHECKOUT / ws / "package.json"
            if orig.exists():
                shutil.copy2(orig, ws_dir / "package.json")

    bun_cache = (CHECKOUT / "node_modules" / ".bun").resolve()
    _stage_node_modules(
        CHECKOUT / "node_modules", work / "node_modules", bun_cache)

    for d in _STAGE_DIRS:
        nested = CHECKOUT / d / "node_modules"
        if nested.is_dir():
            _stage_node_modules(nested, work / d / "node_modules")

    return work


def _pack_family(work, tmpdir_path, pkg_dir, pre_build, dest):
    """Pack a package using the same steps as release-pack-decision.sh."""
    manifest = pkg_dir / "package.json"
    saved = manifest.read_text()
    pack_from = pkg_dir
    staging = Path(tmpdir_path) / f"staging-{pkg_dir.name}"
    staging.mkdir(exist_ok=True)
    try:
        if pre_build:
            result = subprocess.run(
                ["bash", str(work / pre_build), str(pkg_dir), str(staging)],
                capture_output=True, text=True, cwd=str(work), timeout=180)
            if result.returncode != 0:
                raise RuntimeError(f"pre-build failed for {pkg_dir}: {result.stderr}")
            if (staging / "pack-from").is_dir():
                pack_from = staging / "pack-from"
        else:
            data = json.loads(manifest.read_text())
            extensions = (data.get("omp") or {}).get("extensions")
            if extensions and not all(e.startswith("dist/") for e in extensions):
                new_ext = [f"dist/{Path(ext).stem}.js" for ext in extensions]
                data["omp"]["extensions"] = new_ext
                manifest.write_text(json.dumps(data, indent=2))
        result = subprocess.run(
            ["bun", "pm", "pack", "--destination", str(dest)],
            capture_output=True, text=True, cwd=str(pack_from), timeout=120)
        if result.returncode != 0:
            raise RuntimeError(f"bun pm pack failed in {pack_from}: {result.stderr}")
    finally:
        manifest.write_text(saved)
        for artifact in ("dist", "legion"):
            path = pkg_dir / artifact
            if path.exists():
                shutil.rmtree(path)


def _build_baselines(tmpdir_path, work):
    """Pack every family and return a dict of {family: tarball_path}."""
    baselines = {}
    base = Path(tmpdir_path) / "baselines"
    base.mkdir(exist_ok=True)
    for family, pkg_dir, npm_name, pre_build in FAMILIES:
        dest = base / family
        dest.mkdir(exist_ok=True)
        full_pkg = work / pkg_dir
        _pack_family(work, tmpdir_path, full_pkg, pre_build, dest)
        tarballs = list(dest.glob("*.tgz"))
        assert tarballs, f"no tarball for {family}"
        baselines[family] = tarballs[0]
    return baselines


def _ensure_stage():
    """Build the shared staging tree and baselines once, reuse across classes.

    When Bazel runs each test class as a separate process (all with
    tags = ["no-sandbox"]), the working copy and baselines are cached in a
    directory keyed by the PACK_SCRIPT hash.  An advisory lock serialises
    the initial build; subsequent processes find the cache populated and
    copy the working copy (fast copytree vs. a full bun-install rebuild).

    Each process gets its own copy of the working copy so that mutation
    tests can modify files without corrupting other processes or the cache.
    The baselines are read-only tarballs that all processes share directly.
    """
    if _stage["tmpdir"] is not None:
        return
    cache = _cache_root()
    cache.mkdir(parents=True, exist_ok=True)
    lock_path = cache / ".lock"
    ready_marker = cache / ".ready"
    baselines_dir = cache / "baselines"
    cached_work = cache / "work"
    with open(lock_path, "w") as lock_fd:
        fcntl.flock(lock_fd, fcntl.LOCK_EX)
        try:
            if ready_marker.exists() and baselines_dir.is_dir() and cached_work.is_dir():
                ok = all(list((baselines_dir / f).glob("*.tgz")) for f, *_ in FAMILIES)
                if not ok:
                    ready_marker.unlink(missing_ok=True)
            if not ready_marker.exists():
                if cached_work.exists():
                    shutil.rmtree(cached_work)
                if baselines_dir.exists():
                    shutil.rmtree(baselines_dir)
                work = _stage_working_copy(str(cache))
                _build_baselines(str(cache), work)
                ready_marker.write_text("ok\n")
        finally:
            fcntl.flock(lock_fd, fcntl.LOCK_UN)
    # Copy the cached working copy so mutations are isolated per process.
    own = tempfile.TemporaryDirectory()
    atexit.register(own.cleanup)
    work = Path(own.name) / "work"
    shutil.copytree(cached_work, work, symlinks=True)
    baselines = {}
    for family, *_ in FAMILIES:
        tarballs = list((baselines_dir / family).glob("*.tgz"))
        assert tarballs, f"cached baselines missing tarball for {family}"
        baselines[family] = tarballs[0]
    _stage["tmpdir"] = own
    _stage["work"] = work
    _stage["baselines"] = baselines



def _run_decision(test_case, work, baseline_tgz, pkg_dir, npm_name, pre_build):
    """Run release-pack-decision.sh --previous-tarball and return its output."""
    cmd = ["bash", str(PACK_SCRIPT)]
    if pre_build:
        cmd.extend(["--pre-build", pre_build])
    cmd.extend(["--previous-tarball", str(baseline_tgz), str(pkg_dir), npm_name])
    result = subprocess.run(
        cmd, capture_output=True, text=True, cwd=str(work), timeout=180)
    test_case.assertEqual(result.returncode, 0,
                          f"decision script failed: {result.stderr}")
    return result.stdout.strip().split("\n")[-1]


# ---- Test classes, one per Bazel target, each under 60 s ----


class PackContentIdentityTest(unittest.TestCase):
    """Packing the same content twice gives 'unchanged' for every family."""

    @classmethod
    def setUpClass(cls):
        _ensure_stage()

    def test_identity_unchanged(self):
        """Packing the same content twice gives 'unchanged' for every family."""
        work = _stage["work"]
        baselines = _stage["baselines"]
        for family, pkg_dir, npm_name, pre_build in FAMILIES:
            with self.subTest(family=family):
                decision = _run_decision(
                    self, work, baselines[family],
                    work / pkg_dir, npm_name, pre_build)
                self.assertEqual(decision, "unchanged",
                                 f"{family} should be unchanged when content is identical")


class _MutationTestBase:
    """Base class for mutation tests.  Each subclass sets MUTATION_INDEX."""

    MUTATION_INDEX = None  # Set by each subclass.

    @classmethod
    def setUpClass(cls):
        _ensure_stage()

    def test_mutation_detects_correct_families(self):
        mutation = MUTATIONS[self.MUTATION_INDEX]
        work = _stage["work"]
        baselines = _stage["baselines"]
        target = work / mutation["file"]
        checkout_hash = _file_hash(CHECKOUT / mutation["file"])

        original = target.read_text()
        result = subprocess.run(
            ["sed", "-i", mutation["sed"], str(target)],
            capture_output=True, text=True)
        self.assertEqual(result.returncode, 0,
                         f"sed failed: {result.stderr}")
        self.assertNotEqual(target.read_text(), original,
                            f"mutation had no effect on {mutation['file']}")
        try:
            actual_changed = set()
            for family, pkg_dir, npm_name, pre_build in FAMILIES:
                decision = _run_decision(
                    self, work, baselines[family],
                    work / pkg_dir, npm_name, pre_build)
                if decision == "changed":
                    actual_changed.add(family)
            self.assertEqual(
                actual_changed, mutation["expected_changed"],
                f"Mutation '{mutation['label']}' should change "
                f"{mutation['expected_changed']} but changed {actual_changed}")
        finally:
            target.write_text(original)
            for _, pkg_dir_rel, _, _ in FAMILIES:
                for artifact in ("dist", "legion"):
                    path = work / pkg_dir_rel / artifact
                    if path.exists():
                        shutil.rmtree(path)

        after_hash = _file_hash(CHECKOUT / mutation["file"])
        self.assertEqual(
            checkout_hash, after_hash,
            f"checkout {mutation['file']} changed during mutation "
            f"(sha256 {checkout_hash[:16]}.. -> {after_hash[:16]}..)")


class PackContentMutationDispatchTest(_MutationTestBase, unittest.TestCase):
    """dispatch-http.ts: changes all npm-shipped families that import envoy-client."""
    MUTATION_INDEX = 0


class PackContentMutationCardTest(_MutationTestBase, unittest.TestCase):
    """card-age.ts: changes only pi-envoy."""
    MUTATION_INDEX = 1


class PackContentMutationPhaseTest(_MutationTestBase, unittest.TestCase):
    """legion-phase-ops.ts: changes pi-legion, claude-envoy and codex-envoy."""
    MUTATION_INDEX = 2


class PackContentMutationTestFileTest(_MutationTestBase, unittest.TestCase):
    """Test file beside module: changes no packed output (negative control)."""
    MUTATION_INDEX = 3


class PackContentMutationSkillTest(_MutationTestBase, unittest.TestCase):
    """agent-secrets SKILL.md: changes all cipher and envoy families."""
    MUTATION_INDEX = 4


class PackContentControlTest(unittest.TestCase):
    """Non-mutation checks: path triggers, bun resolution, sentinel, workspace links."""

    @classmethod
    def setUpClass(cls):
        _ensure_stage()

    def test_control_a_path_triggers_would_release_test_file(self):
        """Control (a): with path triggers (the old approach), the test-file
        change would plan a release for families whose paths include pi-shared.
        The content-based decision correctly prevents this."""
        version_args = json.loads(
            (SCRIPTS.parent / "release-version-args.json").read_text())
        test_file = "packages/pi-shared/src/legion-phase-ops.test.ts"
        old_trigger_families = set()
        for family, entry in version_args.items():
            if not entry.get("content_decision"):
                continue
            paths = entry.get("paths", [])
            if any(test_file.startswith(p.rstrip("/") + "/") or test_file == p
                   for p in paths if not p.startswith(":(exclude)")):
                old_trigger_families.add(family)
        self.assertTrue(len(old_trigger_families) > 0,
                        "control (a): the test file should match at least one "
                        "family's paths under the old trigger system")

    def _bun_resolve(self, cwd):
        """Run bun require.resolve from cwd and return the resolved Path."""
        script = cwd / ".test-resolve.ts"
        script.write_text(
            'const resolved = require.resolve("@legion/pi-shared/legion-phase-ops");\n'
            'console.log(resolved);\n'
        )
        try:
            result = subprocess.run(
                ["bun", "run", str(script)],
                capture_output=True, text=True, cwd=str(cwd), timeout=30)
            self.assertEqual(result.returncode, 0,
                             f"bun resolve failed: {result.stderr}")
            return Path(result.stdout.strip())
        finally:
            script.unlink(missing_ok=True)

    def test_bun_negative_control_resolves_outside(self):
        """Negative control: planting an outside target in the copied
        tsconfig alias makes bun resolve to the checkout."""
        work = _stage["work"]
        pkg_dir = work / "packages" / "pi-envoy"
        tsconfig = pkg_dir / "tsconfig.json"
        saved = tsconfig.read_text()
        cfg = json.loads(saved)
        cfg["compilerOptions"]["paths"]["@legion/pi-shared/*"] = [
            str(CHECKOUT / "packages" / "pi-shared" / "src" / "*")
        ]
        tsconfig.write_text(json.dumps(cfg, indent=2))
        try:
            resolved = self._bun_resolve(pkg_dir)
            self.assertFalse(
                resolved.is_relative_to(work),
                f"negative control: should resolve outside copy, got {resolved}")
            self.assertTrue(
                resolved.is_relative_to(CHECKOUT),
                f"negative control: should resolve to checkout, got {resolved}")
        finally:
            tsconfig.write_text(saved)

    def test_bun_positive_resolves_inside_copy(self):
        """Bun resolves a workspace import to the private copy."""
        work = _stage["work"]
        pkg_dir = work / "packages" / "pi-envoy"
        resolved = self._bun_resolve(pkg_dir)
        self.assertTrue(
            resolved.is_relative_to(work),
            f"workspace resolved to {resolved}, expected inside {work}")
        self.assertFalse(
            resolved.is_relative_to(CHECKOUT),
            f"workspace resolved to checkout path {resolved}")

    def test_sentinel_checkout_untouched(self):
        """Sentinel: mutations and builds never touch checkout files."""
        work = _stage["work"]
        marker = work / ".pack-content-test-sentinel"
        marker.write_text("sentinel")
        self.assertFalse(
            (CHECKOUT / ".pack-content-test-sentinel").exists(),
            "sentinel marker leaked from working copy to checkout")
        marker.unlink()
        for mutation in MUTATIONS:
            checkout_file = CHECKOUT / mutation["file"]
            content = checkout_file.read_text()
            self.assertNotIn("MUTATED", content,
                             f"checkout {mutation['file']} has a mutation marker")
            self.assertNotIn("mutation marker", content,
                             f"checkout {mutation['file']} has a mutation marker")

    def test_workspace_links_resolve_inside_copy(self):
        """Node modules is private; workspace directories are real copies."""
        work = _stage["work"]
        nm = work / "node_modules"
        self.assertFalse(nm.is_symlink(),
                         "root node_modules should be a real directory, not a symlink")
        bun_cache = nm / ".bun"
        self.assertTrue(bun_cache.is_symlink(),
                        ".bun should be a symlink to the checkout's cache")
        self.assertEqual(
            str(bun_cache.resolve()),
            str((CHECKOUT / "node_modules" / ".bun").resolve()),
            ".bun should point to the checkout's dependency cache")
        pkg = json.loads((work / "package.json").read_text())
        for ws in pkg.get("workspaces", []):
            ws_pkg = work / ws / "package.json"
            self.assertTrue(ws_pkg.exists(),
                            f"workspace {ws} has no package.json in the copy")
            self.assertFalse(ws_pkg.is_symlink(),
                             f"{ws}/package.json should be a real copy, not a symlink")


if __name__ == "__main__":
    unittest.main()

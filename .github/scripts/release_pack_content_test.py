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


def _file_hash(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


class PackContentDecisionTest(unittest.TestCase):
    """The release-pack-decision.sh script compares actual packed contents.

    For self-building packages (pi-envoy, pi-legion, pi-dispatch), the script
    runs the prepack which builds the bundle into dist/.  For Claude Envoy and
    Codex Envoy, it runs the pre-build script which builds dist/ and legion/
    via build.ts (matching the release workflow's verify-build.sh step).

    The comparison normalises only the top-level version field.  All other
    entries — dist/, legion/, links, file modes and dependency metadata — are
    compared, so a bundled-code change is detected for every host.

    For each of the four mutations at today's paths, the test packs every
    family before and after.  Each mutation triggers exactly the families
    whose packed contents changed, and the test-file mutation triggers none.

    All packing and mutation happens inside a private working copy so that
    concurrent builds never see modified source or missing build artifacts.
    """

    PACK_SCRIPT = SCRIPTS / "release-pack-decision.sh"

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

    @staticmethod
    def _stage_node_modules(source_nm, dest_nm, bun_cache=None):
        """Re-create a node_modules directory with private symlinks.

        Preserves relative symlink targets so workspace dependencies resolve
        into the copy and external dependencies resolve through the .bun
        cache.  bun_cache, when given, is an absolute path to the checkout's
        .bun directory (used only for the root node_modules).
        """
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

    # Only these root-level files are copied into the staging tree.
    # Anything else (.git, .npmrc, .env, agent pins, sensitive config)
    # is excluded by not being listed.
    _ROOT_ALLOW = frozenset({"package.json", "bun.lock", ".bun-version"})

    @classmethod
    def _stage_working_copy(cls):
        """Create a private working copy of the checkout.

        Source directories are copied with symlinks=True so that tracked
        relative symlinks (e.g. packages/claude-envoy/skills/ -> skills/)
        are preserved as links.  node_modules is excluded everywhere;
        generated build outputs (dist/, legion/) are excluded only at the
        top level of each package directory, never deeper (tracked source
        such as packages/claude-envoy/src/legion/ is preserved).  Only a
        positive allowlist of root files is copied.

        A private node_modules tree is built at the root and inside each
        copied workspace: .bun points to the checkout's cache for external
        dependency payloads, and every other link preserves its relative
        target so workspace dependencies resolve into the copy's source
        tree.  Workspace entries not among the copied directories get a
        copy of their real package.json (not a stub) so bun's workspace
        validation passes without changing package behaviour.
        """
        work = Path(cls._tmpdir.name) / "work"
        work.mkdir()

        # Build the set of package-top directories where dist/ and legion/
        # are generated build outputs (not tracked source).
        package_tops = {str(CHECKOUT / d) for d in cls._STAGE_DIRS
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

        # Copy only allowed root-level files (package.json, bun.lock,
        # .bun-version).  Excludes .git, .npmrc, .env, agent pins, etc.
        for name in cls._ROOT_ALLOW:
            src = CHECKOUT / name
            if src.is_file():
                shutil.copy2(src, work / name)

        # Copy required source directories.  symlinks=True preserves
        # tracked relative links (e.g. claude-envoy/skills/ entries
        # that point to ../../skills/) so pack-skills.sh sees them as
        # links, not stale copies.
        for d in cls._STAGE_DIRS:
            shutil.copytree(
                CHECKOUT / d, work / d,
                symlinks=True, ignore=_copy_ignore,
            )

        # For workspace dirs not among the copied source, copy their real
        # package.json so bun's workspace validation passes.
        pkg_data = json.loads((work / "package.json").read_text())
        for ws in pkg_data.get("workspaces", []):
            ws_dir = work / ws
            if not ws_dir.exists():
                ws_dir.mkdir(parents=True, exist_ok=True)
                orig = CHECKOUT / ws / "package.json"
                if orig.exists():
                    shutil.copy2(orig, ws_dir / "package.json")

        # Stage root node_modules: .bun -> checkout's cache, all other
        # entries re-created with same relative targets.
        bun_cache = (CHECKOUT / "node_modules" / ".bun").resolve()
        cls._stage_node_modules(
            CHECKOUT / "node_modules", work / "node_modules", bun_cache)

        # Stage nested node_modules inside each copied source directory.
        for d in cls._STAGE_DIRS:
            nested = CHECKOUT / d / "node_modules"
            if nested.is_dir():
                cls._stage_node_modules(nested, work / d / "node_modules")

        return work

    @classmethod
    def setUpClass(cls):
        cls._tmpdir = tempfile.TemporaryDirectory()
        cls._work = cls._stage_working_copy()
        cls._baselines = {}
        base = Path(cls._tmpdir.name) / "baselines"
        base.mkdir()
        for family, pkg_dir, npm_name, pre_build in cls.FAMILIES:
            dest = base / family
            dest.mkdir()
            full_pkg = cls._work / pkg_dir
            cls._pack_family(full_pkg, dest, pre_build)
            tarballs = list(dest.glob("*.tgz"))
            assert tarballs, f"no tarball for {family}"
            cls._baselines[family] = tarballs[0]

    @classmethod
    def tearDownClass(cls):
        cls._tmpdir.cleanup()

    @classmethod
    def _pack_family(cls, pkg_dir, dest, pre_build):
        """Pack a package using the same steps as release-pack-decision.sh."""
        manifest = pkg_dir / "package.json"
        saved = manifest.read_text()
        pack_from = pkg_dir
        staging = Path(cls._tmpdir.name) / f"staging-{pkg_dir.name}"
        staging.mkdir(exist_ok=True)
        try:
            if pre_build:
                # Run the pre-build script (builds dist/, legion/ or pack-from/)
                result = subprocess.run(
                    ["bash", str(cls._work / pre_build), str(pkg_dir), str(staging)],
                    capture_output=True, text=True, cwd=str(cls._work), timeout=180)
                if result.returncode != 0:
                    raise RuntimeError(f"pre-build failed for {pkg_dir}: {result.stderr}")
                if (staging / "pack-from").is_dir():
                    pack_from = staging / "pack-from"
            else:
                # For self-building packages, rewrite omp.extensions to dist/ paths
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
            # Restore manifest
            manifest.write_text(saved)
            # Clean build artifacts
            for artifact in ("dist", "legion"):
                path = pkg_dir / artifact
                if path.exists():
                    shutil.rmtree(path)

    def _run_decision(self, baseline_tgz, pkg_dir, npm_name, pre_build):
        """Run release-pack-decision.sh --previous-tarball and return its output."""
        cmd = ["bash", str(self.PACK_SCRIPT)]
        if pre_build:
            cmd.extend(["--pre-build", pre_build])
        cmd.extend(["--previous-tarball", str(baseline_tgz), str(pkg_dir), npm_name])
        result = subprocess.run(
            cmd, capture_output=True, text=True, cwd=str(self._work), timeout=180)
        self.assertEqual(result.returncode, 0,
                         f"decision script failed: {result.stderr}")
        return result.stdout.strip().split("\n")[-1]

    def test_identity_unchanged(self):
        """Packing the same content twice gives 'unchanged' for every family."""
        for family, pkg_dir, npm_name, pre_build in self.FAMILIES:
            with self.subTest(family=family):
                decision = self._run_decision(
                    self._baselines[family],
                    self._work / pkg_dir,
                    npm_name, pre_build)
                self.assertEqual(decision, "unchanged",
                                 f"{family} should be unchanged when content is identical")

    def test_mutations_detect_correct_families(self):
        """Each mutation changes exactly the expected families' packs."""
        # Record checkout file hashes before any mutation.
        checkout_hashes = {}
        for mutation in self.MUTATIONS:
            checkout_hashes[mutation["file"]] = _file_hash(CHECKOUT / mutation["file"])

        for mutation in self.MUTATIONS:
            target = self._work / mutation["file"]
            with self.subTest(mutation=mutation["label"]):
                # Apply mutation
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
                    for family, pkg_dir, npm_name, pre_build in self.FAMILIES:
                        decision = self._run_decision(
                            self._baselines[family],
                            self._work / pkg_dir,
                            npm_name, pre_build)
                        if decision == "changed":
                            actual_changed.add(family)
                    self.assertEqual(
                        actual_changed, mutation["expected_changed"],
                        f"Mutation '{mutation['label']}' should change "
                        f"{mutation['expected_changed']} but changed {actual_changed}")
                finally:
                    target.write_text(original)
                    # Clean dist/ so next mutation starts fresh
                    for _, pkg_dir_rel, _, _ in self.FAMILIES:
                        for artifact in ("dist", "legion"):
                            path = self._work / pkg_dir_rel / artifact
                            if path.exists():
                                shutil.rmtree(path)

        # Verify checkout files are byte-identical to their pre-mutation state.
        for rel, before_hash in checkout_hashes.items():
            after_hash = _file_hash(CHECKOUT / rel)
            self.assertEqual(
                before_hash, after_hash,
                f"checkout {rel} changed during mutations "
                f"(sha256 {before_hash[:16]}.. -> {after_hash[:16]}..)")

    def test_control_a_path_triggers_would_release_test_file(self):
        """Control (a): with path triggers (the old approach), the test-file
        change would plan a release for families whose paths include pi-shared.
        The content-based decision correctly prevents this."""
        version_args = json.loads(
            (SCRIPTS.parent / "release-version-args.json").read_text())
        test_file = "packages/pi-shared/src/legion-phase-ops.test.ts"
        # Under the old path-based triggers, this file is covered by pi-shared/
        # paths in pi_envoy, pi_legion, pi_dispatch, claude_envoy, codex_envoy.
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
        # Under content-based decisions, the test-file mutation plans NONE
        # (verified by the MUTATIONS test with expected_changed=set())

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
        pkg_dir = self._work / "packages" / "pi-envoy"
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
                resolved.is_relative_to(self._work),
                f"negative control: should resolve outside copy, got {resolved}")
            self.assertTrue(
                resolved.is_relative_to(CHECKOUT),
                f"negative control: should resolve to checkout, got {resolved}")
        finally:
            tsconfig.write_text(saved)

    def test_bun_positive_resolves_inside_copy(self):
        """Bun resolves a workspace import to the private copy."""
        pkg_dir = self._work / "packages" / "pi-envoy"
        resolved = self._bun_resolve(pkg_dir)
        self.assertTrue(
            resolved.is_relative_to(self._work),
            f"workspace resolved to {resolved}, expected inside {self._work}")
        self.assertFalse(
            resolved.is_relative_to(CHECKOUT),
            f"workspace resolved to checkout path {resolved}")

    def test_sentinel_checkout_untouched(self):
        """Sentinel: mutations and builds never touch checkout files."""
        marker = self._work / ".pack-content-test-sentinel"
        marker.write_text("sentinel")
        self.assertFalse(
            (CHECKOUT / ".pack-content-test-sentinel").exists(),
            "sentinel marker leaked from working copy to checkout")
        marker.unlink()
        for mutation in self.MUTATIONS:
            checkout_file = CHECKOUT / mutation["file"]
            content = checkout_file.read_text()
            self.assertNotIn("MUTATED", content,
                             f"checkout {mutation['file']} has a mutation marker")
            self.assertNotIn("mutation marker", content,
                             f"checkout {mutation['file']} has a mutation marker")

    def test_workspace_links_resolve_inside_copy(self):
        """Node modules is private; workspace directories are real copies."""
        nm = self._work / "node_modules"
        self.assertFalse(nm.is_symlink(),
                         "root node_modules should be a real directory, not a symlink")
        bun_cache = nm / ".bun"
        self.assertTrue(bun_cache.is_symlink(),
                        ".bun should be a symlink to the checkout's cache")
        self.assertEqual(
            str(bun_cache.resolve()),
            str((CHECKOUT / "node_modules" / ".bun").resolve()),
            ".bun should point to the checkout's dependency cache")
        pkg = json.loads((self._work / "package.json").read_text())
        for ws in pkg.get("workspaces", []):
            ws_pkg = self._work / ws / "package.json"
            self.assertTrue(ws_pkg.exists(),
                            f"workspace {ws} has no package.json in the copy")
            self.assertFalse(ws_pkg.is_symlink(),
                             f"{ws}/package.json should be a real copy, not a symlink")


if __name__ == "__main__":
    unittest.main()

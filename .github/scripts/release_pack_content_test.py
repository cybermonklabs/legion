import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


SCRIPTS = Path(__file__).resolve().parent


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
    """

    REPO_ROOT = SCRIPTS.parent.parent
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

    @classmethod
    def setUpClass(cls):
        cls._tmpdir = tempfile.TemporaryDirectory()
        cls._baselines = {}
        base = Path(cls._tmpdir.name) / "baselines"
        base.mkdir()
        for family, pkg_dir, npm_name, pre_build in cls.FAMILIES:
            dest = base / family
            dest.mkdir()
            full_pkg = cls.REPO_ROOT / pkg_dir
            cls._pack_family(full_pkg, dest, pre_build)
            tarballs = list(dest.glob("*.tgz"))
            assert tarballs, f"no tarball for {family}"
            cls._baselines[family] = tarballs[0]

    @classmethod
    def tearDownClass(cls):
        # Clean dist/ and legion/ left by prepack or pre-build
        for _, pkg_dir, _, _ in cls.FAMILIES:
            for artifact in ("dist", "legion"):
                path = cls.REPO_ROOT / pkg_dir / artifact
                if path.exists():
                    shutil.rmtree(path)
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
                    ["bash", str(cls.REPO_ROOT / pre_build), str(pkg_dir), str(staging)],
                    capture_output=True, text=True, cwd=str(cls.REPO_ROOT), timeout=180)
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
            cmd, capture_output=True, text=True, cwd=str(self.REPO_ROOT), timeout=180)
        self.assertEqual(result.returncode, 0,
                         f"decision script failed: {result.stderr}")
        return result.stdout.strip().split("\n")[-1]

    def test_identity_unchanged(self):
        """Packing the same content twice gives 'unchanged' for every family."""
        for family, pkg_dir, npm_name, pre_build in self.FAMILIES:
            with self.subTest(family=family):
                decision = self._run_decision(
                    self._baselines[family],
                    self.REPO_ROOT / pkg_dir,
                    npm_name, pre_build)
                self.assertEqual(decision, "unchanged",
                                 f"{family} should be unchanged when content is identical")

    def test_mutations_detect_correct_families(self):
        """Each mutation changes exactly the expected families' packs."""
        for mutation in self.MUTATIONS:
            target = self.REPO_ROOT / mutation["file"]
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
                            self.REPO_ROOT / pkg_dir,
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
                            path = self.REPO_ROOT / pkg_dir_rel / artifact
                            if path.exists():
                                shutil.rmtree(path)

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

if __name__ == "__main__":
    unittest.main()

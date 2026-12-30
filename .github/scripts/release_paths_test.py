"""Each family's paths in release-version-args.json cover the code that the family ships.

A commit outside those paths releases nothing. envoy_infra has no list: release-plan-envoy-infra.sh
asks go for its paths.

HostDispatchContentTest (further below) exercises the production prebuild
and release-pack-decision.sh comparison path for the two host Dispatch families
whose package roots do not yet have tracked source (claude_code_dispatch and
codex_dispatch).  It runs under a separate Bazel target that provides bun, jq
and tar.
"""

import atexit
import json
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
import unittest


SCRIPTS = Path(__file__).resolve().parent
ROOT = SCRIPTS.parent.parent
FAMILIES = json.loads((SCRIPTS.parent / "release-version-args.json").read_text())
UNSHIPPED = {"@legion/dispatch-e2e", "@legion/test-fixtures"}


def covered(path, paths):
    excluded = [entry.removeprefix(":(exclude)") for entry in paths if entry.startswith(":(exclude)")]
    return any(path == entry or entry.endswith("/") and path.startswith(entry) for entry in paths) and not any(
        path.startswith(entry.rstrip("/") + "/") for entry in excluded
    )


def go_packages(family):
    labels = (ROOT / f"{family}_release_packages").read_text().split()
    return {label[2:].split(":")[0] for label in labels if label.startswith("//")}


def plugin_packages(family):
    """The family's own package and each workspace package it depends on, through the others too."""
    manifests = {}
    for pattern in ("packages/*/package.json", "packages/*/*/package.json", "plugins/*/package.json"):
        for file in ROOT.glob(pattern):
            manifest = json.loads(file.read_text())
            manifests[manifest["name"]] = (file.parent.relative_to(ROOT).as_posix(), manifest)
    found, waiting = {}, ["@sjawhar/" + family.replace("_", "-")]
    while waiting:
        name = waiting.pop()
        if name in found:
            continue
        found[name], manifest = manifests[name]
        for kind in ("dependencies", "devDependencies"):
            waiting += [
                dependency for dependency, version in manifest.get(kind, {}).items()
                if version.startswith("workspace:") and dependency not in UNSHIPPED
            ]
    return set(found.values())


class ReleasePathsTest(unittest.TestCase):
    def test_go_families_cover_every_package_their_programs_are_built_from(self):
        for family in ("legion", "legion_envoy"):
            with self.subTest(family=family):
                packages = go_packages(family)
                self.assertGreater(len(packages), 100)
                self.assertEqual(sorted(package for package in packages if not covered(package + "/", FAMILIES[family]["paths"])), [])

    def test_the_go_programs_are_the_ones_the_release_builds(self):
        for family, module, sources in (
            ("legion", "packages/daemon", ("scripts/release-build-legion.sh",)),
            ("legion_envoy", "packages/envoy", ("scripts/release-build-agent-secrets.sh", "workflows/release.yaml")),
        ):
            with self.subTest(family=family):
                text = "\n".join((SCRIPTS.parent / source).read_text() for source in sources)
                built = {f"{module}/cmd/{program}" for program in re.findall(r"(?:\./cmd/|\bagent-secrets[\w-]*=)([\w-]+)", text)}
                self.assertEqual({package for package in go_packages(family) if package.rpartition("/")[0] == f"{module}/cmd"}, built)

    def test_plugin_families_cover_every_workspace_package_they_are_built_from(self):
        for family in ("pi_envoy", "pi_legion", "pi_dispatch", "claude_envoy", "codex_envoy"):
            with self.subTest(family=family):
                packages = plugin_packages(family)
                if family != "codex_envoy":
                    self.assertIn("packages/pi-shared", packages)
                self.assertEqual(sorted(package for package in packages if not covered(package + "/", FAMILIES[family]["paths"])), [])

    def test_every_dispatch_skill_is_in_the_host_dispatch_families(self):
        """skills/asd-ste100/ and skills/plain-words/ name claude-code-dispatch and
        codex-dispatch in their front matter, so a change to either skill must
        trigger a release of both host Dispatch families.  This test reads the
        front matter to discover which skills claim each family, then asserts
        that every claimed skill directory appears in the family's patch_paths
        and paths lists in release-version-args.json."""
        front_matter_pat = re.compile(r'^---\n([\s\S]*?)\n---\n')
        skills_root = ROOT / "skills"
        # Map plugin name -> set of skill directory names that claim it.
        plugin_skills = {}
        for skill_dir in sorted(skills_root.iterdir()):
            skill_md = skill_dir / "SKILL.md"
            if not skill_dir.is_dir() or not skill_md.exists():
                continue
            match = front_matter_pat.match(skill_md.read_text())
            if match is None:
                continue
            for line in match.group(1).split("\n"):
                if line.strip().startswith("plugins:"):
                    for name in line.split(":", 1)[1].strip().split():
                        plugin_skills.setdefault(name, set()).add(skill_dir.name)
        for family, plugin in (
            ("claude_code_dispatch", "claude-code-dispatch"),
            ("codex_dispatch", "codex-dispatch"),
            ("pi_dispatch", "pi-dispatch"),
        ):
            with self.subTest(family=family):
                expected_skills = plugin_skills.get(plugin, set())
                self.assertGreater(len(expected_skills), 0, f"no skills claim {plugin}")
                entry = FAMILIES[family]
                for skill_name in sorted(expected_skills):
                    skill_path = f"skills/{skill_name}/"
                    self.assertIn(skill_path, entry["patch_paths"],
                                  f"{skill_path} missing from {family} patch_paths")
                    self.assertIn(skill_path, entry["paths"],
                                  f"{skill_path} missing from {family} paths")


# ---------------------------------------------------------------------------
# Host Dispatch content comparison
# ---------------------------------------------------------------------------

# Two skills that name both host Dispatch plugins in their front matter.
_FIXTURE_SKILLS = ("asd-ste100", "plain-words")

# The families under test: family key, package root, prebuild script, npm name.
_HOST_DISPATCH = (
    (
        "claude_code_dispatch",
        "packages/claude-code-dispatch",
        ".github/scripts/release-pack-prebuild-claude-dispatch.sh",
        "@sjawhar/claude-code-dispatch",
    ),
    (
        "codex_dispatch",
        "plugins/codex-dispatch",
        ".github/scripts/release-pack-prebuild-codex-dispatch.sh",
        "@sjawhar/codex-dispatch",
    ),
)

# A Bun-compatible build script for the Claude Code Dispatch fixture.
# Copies src/index.ts → dist/index.js and skills/ → dist/skills/.
_CLAUDE_BUILD_TS = """\
import { cpSync, mkdirSync, copyFileSync, existsSync } from "fs";
mkdirSync("dist", { recursive: true });
copyFileSync("src/index.ts", "dist/index.js");
if (existsSync("skills")) cpSync("skills", "dist/skills", { recursive: true });
"""

_FIXTURE_INDEX = "// host-dispatch fixture\nexport {};\n"

_stage = {"tmpdir": None}


def _ensure_fixture_tmpdir():
    """Return a persistent tmpdir for host Dispatch fixtures."""
    if _stage["tmpdir"] is None:
        _stage["tmpdir"] = tempfile.TemporaryDirectory()
        atexit.register(_stage["tmpdir"].cleanup)
    return _stage["tmpdir"].name


def _build_fixture_package(tmpdir, family, pkg_root, prebuild_script):
    """Create a controlled fixture package at an absolute path.

    Returns the absolute path to the fixture package directory.

    The fixture contains:
      - package.json (with name, version, files list, and optional build script)
      - src/index.ts (a trivial source file)
      - scripts/build.ts (Claude only; Bun-runnable build)
      - skills/<name>/SKILL.md for each selected skill (copied from checkout)

    The production prebuild script runs inside this package:
      - claude-dispatch: ``bun scripts/build.ts``
      - codex-dispatch:  ``bun run build``
    """
    pkg_dir = Path(tmpdir) / family
    if pkg_dir.exists():
        shutil.rmtree(pkg_dir)
    pkg_dir.mkdir(parents=True)

    # Determine fixture type from the prebuild script.
    is_claude = "claude-dispatch" in prebuild_script

    # package.json
    pkg_json = {
        "name": f"@sjawhar/{family.replace('_', '-')}",
        "version": "0.0.0",
        "files": ["dist"],
    }
    if not is_claude:
        # Codex: build via package.json scripts.build
        pkg_json["scripts"] = {
            "build": (
                "mkdir -p dist"
                " && cp src/index.ts dist/index.js"
                " && { test -d skills && cp -r skills dist/skills || true; }"
            ),
        }
    (pkg_dir / "package.json").write_text(json.dumps(pkg_json, indent=2) + "\n")

    # Source file.
    (pkg_dir / "src").mkdir()
    (pkg_dir / "src" / "index.ts").write_text(_FIXTURE_INDEX)

    # Build script for Claude.
    if is_claude:
        (pkg_dir / "scripts").mkdir()
        (pkg_dir / "scripts" / "build.ts").write_text(_CLAUDE_BUILD_TS)

    # Copy selected skills from the checkout.
    for skill_name in _FIXTURE_SKILLS:
        src_skill = ROOT / "skills" / skill_name
        dst_skill = pkg_dir / "skills" / skill_name
        if src_skill.is_dir():
            shutil.copytree(src_skill, dst_skill)

    return pkg_dir


def _pack_fixture(fixture_pkg, prebuild_script):
    """Run the production prebuild and bun pm pack on a fixture package.

    Returns the path to the tarball.  Uses the same absolute-path code
    path that release-pack-decision.sh takes: the package is copied into
    an isolated directory, version is stamped, the prebuild runs, and
    ``bun pm pack`` produces the tarball.
    """
    tmpdir = _ensure_fixture_tmpdir()
    work = Path(tmpdir) / f"pack-{fixture_pkg.name}"
    if work.exists():
        shutil.rmtree(work)
    work.mkdir()

    # Isolate: copy the fixture package.
    isolated = work / "isolated"
    shutil.copytree(fixture_pkg, isolated)

    # Stamp version (matching decision script line 154).
    manifest = isolated / "package.json"
    stamp = subprocess.run(
        ["jq", "--arg", "v", "0.0.1", ".version = $v"],
        input=manifest.read_text(),
        capture_output=True, text=True, check=True)
    manifest.write_text(stamp.stdout)

    # Run the production prebuild.
    abs_prebuild = str(ROOT / prebuild_script)
    staging = work / "staging"
    staging.mkdir()
    result = subprocess.run(
        ["bash", abs_prebuild, str(isolated), ".", str(staging), "0.0.1"],
        capture_output=True, text=True, cwd=str(isolated), timeout=60)
    if result.returncode != 0:
        raise RuntimeError(
            f"prebuild failed for {fixture_pkg.name}: {result.stderr}")

    pack_from = isolated
    if (staging / "pack-from").is_dir():
        pack_from = staging / "pack-from"

    dest = work / "tarballs"
    dest.mkdir()
    result = subprocess.run(
        ["bun", "pm", "pack", "--destination", str(dest)],
        capture_output=True, text=True, cwd=str(pack_from), timeout=60)
    if result.returncode != 0:
        raise RuntimeError(
            f"bun pm pack failed for {fixture_pkg.name}: {result.stderr}")

    tarballs = list(dest.glob("*.tgz"))
    if not tarballs:
        raise RuntimeError(f"no tarball produced for {fixture_pkg.name}")
    return tarballs[0]


def _run_decision(baseline_tgz, fixture_pkg, prebuild_script, npm_name):
    """Run release-pack-decision.sh --previous-tarball with an absolute fixture
    package path.

    Returns the last line of stdout (``changed`` or ``unchanged``).
    """
    script = str(ROOT / ".github/scripts/release-pack-decision.sh")
    abs_prebuild = str(ROOT / prebuild_script)
    cmd = [
        "bash", script,
        "--pre-build", abs_prebuild,
        "--previous-tarball", str(baseline_tgz),
        str(fixture_pkg),
        npm_name,
    ]
    result = subprocess.run(
        cmd, capture_output=True, text=True, timeout=120)
    if result.returncode != 0:
        raise AssertionError(
            f"release-pack-decision.sh failed (rc={result.returncode}):\n"
            f"{result.stderr}")
    return result.stdout.strip().split("\n")[-1]


class HostDispatchContentTest(unittest.TestCase):
    """Production prebuild and content comparison for host Dispatch families.

    Each family's package root has no tracked source yet.  This test creates
    controlled fixture packages, runs the production prebuild scripts
    (release-pack-prebuild-claude-dispatch.sh and
    release-pack-prebuild-codex-dispatch.sh), and compares tarballs through
    release-pack-decision.sh --previous-tarball.

    Cases:
      - Identical fixture → "unchanged"
      - Modified skill content → "changed"
      - Removed skill directory → "changed"

    Test setup distinguishes a failing git command from a clean empty result.
    """

    def test_host_dispatch_identity_unchanged(self):
        """Packing the same fixture twice through the production prebuild and
        comparison path produces 'unchanged'."""
        for family, pkg_root, prebuild, npm_name in _HOST_DISPATCH:
            with self.subTest(family=family):
                tmpdir = _ensure_fixture_tmpdir()
                fixture_pkg = _build_fixture_package(
                    tmpdir, family, pkg_root, prebuild)
                baseline = _pack_fixture(fixture_pkg, prebuild)
                decision = _run_decision(
                    baseline, fixture_pkg, prebuild, npm_name)
                self.assertEqual(
                    decision, "unchanged",
                    f"{family} identity packing should be 'unchanged', "
                    f"got '{decision}'")

    def test_host_dispatch_changed_skill_detected(self):
        """Modifying a skill's content in the fixture makes the comparison
        return 'changed'."""
        for family, pkg_root, prebuild, npm_name in _HOST_DISPATCH:
            with self.subTest(family=family):
                tmpdir = _ensure_fixture_tmpdir()
                fixture_pkg = _build_fixture_package(
                    tmpdir, family, pkg_root, prebuild)
                baseline = _pack_fixture(fixture_pkg, prebuild)

                # Mutate a skill.
                skill_md = fixture_pkg / "skills" / _FIXTURE_SKILLS[0] / "SKILL.md"
                self.assertTrue(skill_md.exists(),
                                f"fixture skill {_FIXTURE_SKILLS[0]} not found")
                skill_md.write_text(
                    skill_md.read_text() + "\n<!-- mutated -->\n")

                decision = _run_decision(
                    baseline, fixture_pkg, prebuild, npm_name)
                self.assertEqual(
                    decision, "changed",
                    f"{family} changed-skill packing should be 'changed', "
                    f"got '{decision}'")

    def test_host_dispatch_removed_skill_detected(self):
        """Removing a skill directory from the fixture makes the comparison
        return 'changed'."""
        for family, pkg_root, prebuild, npm_name in _HOST_DISPATCH:
            with self.subTest(family=family):
                tmpdir = _ensure_fixture_tmpdir()
                fixture_pkg = _build_fixture_package(
                    tmpdir, family, pkg_root, prebuild)
                baseline = _pack_fixture(fixture_pkg, prebuild)

                # Remove a skill directory.
                skill_dir = fixture_pkg / "skills" / _FIXTURE_SKILLS[0]
                self.assertTrue(skill_dir.exists(),
                                f"fixture skill {_FIXTURE_SKILLS[0]} not found")
                shutil.rmtree(skill_dir)

                decision = _run_decision(
                    baseline, fixture_pkg, prebuild, npm_name)
                self.assertEqual(
                    decision, "changed",
                    f"{family} removed-skill packing should be 'changed', "
                    f"got '{decision}'")

    def test_host_dispatch_package_roots_have_no_tracked_source(self):
        """The package roots for host Dispatch families have no tracked files.

        This confirms the content-decision path skips these families until
        a commit adds source.  The test distinguishes a failing git command
        (nonzero exit) from a clean empty result (zero exit, empty stdout).
        """
        for family, pkg_root, prebuild, npm_name in _HOST_DISPATCH:
            with self.subTest(family=family):
                result = subprocess.run(
                    ["git", "ls-files", "--", pkg_root],
                    capture_output=True, text=True, cwd=str(ROOT))
                self.assertEqual(
                    result.returncode, 0,
                    f"git ls-files failed for {pkg_root} "
                    f"(rc={result.returncode}): {result.stderr}")
                self.assertEqual(
                    result.stdout.strip(), "",
                    f"{pkg_root} has tracked files; expected none "
                    f"until package lands: {result.stdout.strip()}")

    def test_host_dispatch_configuration_complete(self):
        """Each host Dispatch family has a complete release-version-args entry
        and an executable prebuild script on disk."""
        for family, pkg_root, prebuild_script, npm_name in _HOST_DISPATCH:
            with self.subTest(family=family):
                entry = FAMILIES[family]
                self.assertTrue(entry.get("content_decision"),
                                f"{family} must use content_decision")
                self.assertEqual(entry.get("pre_build"), prebuild_script)
                self.assertIsInstance(entry.get("npm"), list)
                self.assertGreater(len(entry["npm"]), 0)
                self.assertIsInstance(entry.get("paths"), list)
                self.assertIsInstance(entry.get("patch_paths"), list)
                script_path = ROOT / prebuild_script
                self.assertTrue(script_path.exists(),
                                f"{prebuild_script} not found")
                self.assertTrue(script_path.stat().st_mode & 0o111,
                                f"{prebuild_script} is not executable")

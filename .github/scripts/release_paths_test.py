"""Each family's paths in release-version-args.json cover the code that the family ships.

A commit outside those paths releases nothing. envoy_infra has no list: release-plan-envoy-infra.sh
asks go for its paths.
"""

import json
from pathlib import Path
import re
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


def with_called(workflow, seen=None):
    """The workflow's text and the text of each local workflow it calls, through further calls:
    a called workflow's jobs build in the caller's run."""
    seen = set() if seen is None else seen
    if workflow in seen:
        return []
    seen.add(workflow)
    text = (SCRIPTS.parent / "workflows" / workflow).read_text()
    called = re.findall(r"^\s*uses: \./\.github/workflows/([\w.-]+)\s*$", text, re.MULTILINE)
    return [text, *(part for name in called for part in with_called(name, seen))]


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
            ("legion_envoy", "packages/envoy", ("scripts/release-build-agent-secrets.sh", "scripts/release-build-envoy-follow.sh", "workflows/release.yaml")),
        ):
            with self.subTest(family=family):
                text = "\n".join(
                    part for source in sources
                    for part in (with_called(source.removeprefix("workflows/")) if source.startswith("workflows/")
                                 else [(SCRIPTS.parent / source).read_text()])
                )
                built = {f"{module}/cmd/{program}" for program in re.findall(r"(?:\./cmd/|\bagent-secrets[\w-]*=)([\w-]+)", text)}
                self.assertEqual({package for package in go_packages(family) if package.rpartition("/")[0] == f"{module}/cmd"}, built)

    def test_plugin_families_cover_every_workspace_package_they_are_built_from(self):
        for family in ("pi_envoy", "pi_legion", "pi_dispatch", "claude_envoy", "codex_envoy", "codex_dispatch"):
            with self.subTest(family=family):
                packages = plugin_packages(family)
                if family == "codex_envoy":
                    packages |= plugin_packages("claude_envoy")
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

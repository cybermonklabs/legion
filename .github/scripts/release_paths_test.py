"""Each family's paths in release-version-args.json cover the code that the family ships.

A commit outside those paths releases nothing. envoy_infra has no list: release-plan-envoy-infra.sh
asks go for its paths.
"""

import ast
import fnmatch
from functools import lru_cache
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile
import unittest

import yaml


SCRIPTS = Path(__file__).resolve().parent
ROOT = SCRIPTS.parent.parent
FAMILIES = json.loads((SCRIPTS.parent / "release-version-args.json").read_text())
UNSHIPPED = {"@legion/dispatch-e2e", "@legion/test-fixtures"}


def pathspec_matches(spec, path):
    """git's default pathspec match: the path itself, a directory above it, or a wildcard pattern whose * crosses /."""
    spec, path = spec.rstrip("/"), path.rstrip("/")
    return path == spec or path.startswith(spec + "/") or any(c in spec for c in "*?[") and fnmatch.fnmatchcase(path, spec)


def covered(path, paths):
    """Whether `git log -- <paths>` sees a change to path (a file, or a directory written with a trailing /)."""
    excluded = [entry.removeprefix(":(exclude)") for entry in paths if entry.startswith(":(exclude)")]
    included = [entry for entry in paths if not entry.startswith(":(exclude)")]
    return any(pathspec_matches(entry, path) for entry in included) and not any(
        pathspec_matches(entry, path) for entry in excluded
    )


def runfile(variable, default):
    """A program the Bazel target names by its runfiles path (rlocationpath); a direct run may name any path."""
    value = os.environ.get(variable)
    if not value:
        return default
    runfiles = os.environ.get("TEST_SRCDIR")
    return str(Path(runfiles) / value if runfiles else Path(value).resolve())


def go_packages(family):
    labels = (ROOT / f"{family}_release_packages").read_text().split()
    return {label[2:].split(":")[0] for label in labels if label.startswith("//")}


def go_sources(family):
    """The repository files the family's programs are built from: the source files of their build graph."""
    labels = (ROOT / f"{family}_release_sources").read_text().split()
    return {label[2:].lstrip(":").replace(":", "/", 1) for label in labels if label.startswith("//")}


def missed_by_git(files, paths):
    """The files that `git log -- <paths>` would not see, asked of git over a scratch index that holds them."""
    return missed_by_git_each(files, [paths])[0]


def missed_by_git_each(files, lists):
    """missed_by_git for each of several lists of paths, over one scratch index."""
    with tempfile.TemporaryDirectory() as scratch:
        for path in files:
            (Path(scratch) / path).parent.mkdir(parents=True, exist_ok=True)
            (Path(scratch) / path).touch()
        env = dict(os.environ, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull)
        subprocess.run(["git", "init", "-q"], cwd=scratch, env=env, check=True)
        subprocess.run(["git", "add", "-A"], cwd=scratch, env=env, check=True)
        listed = [subprocess.run(["git", "ls-files", "-z", "--", *paths], cwd=scratch, env=env, check=True,
                                 stdout=subprocess.PIPE, text=True).stdout.split("\0") for paths in lists]
    return [sorted(set(files) - set(seen)) for seen in listed]


@lru_cache(maxsize=None)
def tracked_paths():
    """The checkout's files: `git ls-files` in a checkout. Under Bazel, where the test runs in a copy of its
    runfiles and no git repository, the paths of the //:tree_paths listing that LEGION_TREE_PATHS names: the
    path of each source file of the //:tree aggregate, the files alone and none of their contents."""
    listing = runfile("LEGION_TREE_PATHS", None)
    if listing:
        paths = Path(listing).read_text().split("\n")
    else:
        paths = subprocess.run(["git", "ls-files", "-z"], cwd=ROOT, check=True, stdout=subprocess.PIPE, text=True).stdout.split("\0")
    paths = frozenset(path for path in paths if path)
    if not paths:
        raise AssertionError(f"no file listed in {listing or 'git ls-files'}: the test would read an empty checkout")
    return paths


@lru_cache(maxsize=None)
def tracked_directories():
    """Each directory that holds a tracked file, at any depth, as a path from the repository's root."""
    return frozenset(path.rsplit("/", i)[0] for path in tracked_paths() for i in range(1, path.count("/") + 1))


def workspace_manifests():
    """Each workspace package of the root package.json's workspaces, by its name: (directory, manifest)."""
    manifests = {}
    for directory in json.loads((ROOT / "package.json").read_text())["workspaces"]:
        if any(character in directory for character in "*?[{!"):
            raise AssertionError(f"the root package.json's workspaces hold the pattern {directory}, which this walk does not expand")
        manifest = json.loads((ROOT / directory / "package.json").read_text())
        manifests[manifest["name"]] = (directory, manifest)
    return manifests


def plugin_packages(family):
    """The family's own package and each workspace package it depends on, through the others too.

    Bun links a workspace package for every specifier it accepts for one (workspace:, a range or an exact
    version the package's version meets, file: and link: paths), so the walk follows each dependency of every
    kind whose name is a workspace package's, whatever its specifier, and each file:, link: or portal: path
    that is a workspace's directory. A local path outside the workspaces, an npm: alias and a bundled
    dependency list that names a workspace package fail it: it does not read them."""
    manifests = workspace_manifests()
    directories = {directory: name for name, (directory, _) in manifests.items()}
    found, waiting = {}, ["@sjawhar/" + family.replace("_", "-")]
    while waiting:
        name = waiting.pop()
        if name in found:
            continue
        found[name], manifest = manifests[name]
        for kind in ("bundleDependencies", "bundledDependencies"):
            bundled = manifest.get(kind) or []
            unread = [dependency for dependency in (bundled if isinstance(bundled, list) else manifest.get("dependencies", {}))
                      if dependency in manifests]
            if unread:
                raise AssertionError(f"{name} bundles workspace packages under {kind}, which this walk does not read: {unread}")
        for kind in ("dependencies", "devDependencies", "optionalDependencies", "peerDependencies"):
            for dependency, specifier in manifest.get(kind, {}).items():
                local = re.match(r"(?:file|link|portal):(.*)", specifier)
                if local:
                    directory = os.path.normpath(os.path.join(found[name], local[1]))
                    if directory not in directories:
                        raise AssertionError(f"{name} {kind} {dependency} is the local path {specifier}, no workspace's directory")
                    dependency = directories[directory]
                elif specifier.startswith("npm:") and re.match(r"npm:(@?[^@]+)", specifier)[1] in manifests:
                    raise AssertionError(f"{name} {kind} {dependency} is the npm: alias {specifier}, which this walk does not read")
                if dependency in manifests and dependency not in UNSHIPPED:
                    waiting.append(dependency)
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


def trigger_matches(patterns, path):
    """Whether GitHub's on.<event>.paths filter matches a changed file, for the two forms pull_request_paths
    admits: a literal path, which matches that file alone, and "<directory>/**", which matches every file
    below the directory (`**` matches any characters, `/` among them: GitHub's filter pattern cheat sheet)."""
    return any(path == pattern or pattern.endswith("/**") and path.startswith(pattern[:-2]) for pattern in patterns)


def pull_request_paths(test):
    """The CLI workflow's pull_request paths, refusing every key and pattern form trigger_matches does not read:
    no branch filter (every base branch, main among them), no negation, no wildcard but a final /**."""
    document = yaml.safe_load((SCRIPTS.parent / "workflows/release-legion-cli.yaml").read_text())
    trigger = document.get("on", document.get(True))["pull_request"]
    test.assertEqual(sorted(set(trigger) - {"types", "paths"}), [])
    test.assertLessEqual({"opened", "synchronize", "ready_for_review"}, set(trigger["types"]))
    patterns = trigger["paths"]
    test.assertGreater(len(patterns), 0)
    literal = re.compile(r"[\w.-]+(?:/[\w.-]+)*")
    test.assertEqual([pattern for pattern in patterns if not literal.fullmatch(pattern.removesuffix("/**"))], [])
    return patterns


class ReleasePathsTest(unittest.TestCase):
    def test_covered_reads_paths_as_git_does(self):
        # release-bump.sh hands a family's paths to `git log --`, so covered() must answer as git does:
        # for every family's lists, and for an exact file excluded.
        lists = [entries for family in FAMILIES.values() if isinstance(family, dict)
                 for key in ("paths", "patch_paths") if (entries := family.get(key))]
        lists.append(["tools/", ":(exclude)tools/go.mod"])
        files = set()
        for entries in lists:
            for entry in entries:
                spec = entry.removeprefix(":(exclude)")
                stem = re.split(r"[*?\[]", spec, maxsplit=1)[0].rstrip("/")
                files |= {stem + "x/f"}
                if spec == stem:
                    files |= {stem, stem + ".x"}
                else:
                    files |= {f"{stem}/a.go", f"{stem}/x/a_test.go", f"{stem}/x/testdata/f", f"{stem}/x/y/testdata/z/b.go"}
        files = {path for path in files if not any(other.startswith(path + "/") for other in files)}
        self.assertIn("tools/go.mod", files)
        with tempfile.TemporaryDirectory() as scratch:
            for path in files:
                (Path(scratch) / path).parent.mkdir(parents=True, exist_ok=True)
                (Path(scratch) / path).touch()
            env = dict(os.environ, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull)
            subprocess.run(["git", "init", "-q"], cwd=scratch, env=env, check=True)
            subprocess.run(["git", "add", "-A"], cwd=scratch, env=env, check=True)
            for entries in lists:
                with self.subTest(paths=entries):
                    listed = subprocess.run(["git", "ls-files", "-z", "--", *entries], cwd=scratch, env=env, check=True,
                                            stdout=subprocess.PIPE, text=True).stdout.split("\0")
                    seen = {path for path in listed if path}
                    self.assertNotEqual(seen, set())
                    self.assertEqual(sorted(path for path in files if covered(path, entries)), sorted(seen))

    def test_go_families_cover_every_file_their_programs_are_built_from(self):
        for family in ("legion", "legion_envoy"):
            with self.subTest(family=family):
                sources = go_sources(family)
                self.assertGreater(len(sources), 100)
                self.assertEqual(missed_by_git(sources, FAMILIES[family]["paths"]), [])

    def test_cli_paths_cover_the_programs_declared_for_release(self):
        programs = ast.literal_eval((ROOT / "BUILD.bazel").read_text().split("_RELEASE_PROGRAMS = ", 1)[1].split("\n}", 1)[0] + "\n}")
        cli_programs = programs.get("legion_cli")
        self.assertIsNotNone(cli_programs, "the CLI family needs its own program list")
        binaries = json.loads((SCRIPTS.parent / "legion-cli.json").read_text())["binaries"]
        self.assertEqual(set(cli_programs), {"//" + entry["package"] for entry in binaries.values()})
        query = ROOT / "legion_cli_release_sources"
        if not binaries:
            self.assertFalse(query.exists())
            return
        sources = go_sources("legion_cli")
        for entry in binaries.values():
            self.assertTrue(any(path.startswith(entry["package"] + "/") for path in sources), entry["package"])
        self.assertEqual(missed_by_git(sources, FAMILIES["legion_cli"]["paths"]), [])

    def test_cli_paths_cover_the_release_tool_files(self):
        sources = go_sources("legion_cli_tool")
        self.assertTrue(any(path.startswith("tools/legion-cli-release/cmd/legion-cli-release/") for path in sources), sources)
        self.assertEqual(missed_by_git(sources, FAMILIES["legion_cli"]["paths"]), [])

    def test_cli_npm_packages_are_the_ones_the_release_builds(self):
        # The names come from legion-cli-release build itself, over the listed targets, with a stand-in
        # go; the release planner and the publisher read the names from release-version-args.json.
        producer = runfile("LEGION_CLI_RELEASE_TEST_BINARY", "legion-cli-release")
        fake_go = runfile("LEGION_CLI_GO_TEST_BINARY", None)
        targets = json.loads((SCRIPTS.parent / "legion-cli.json").read_text())["targets"]
        fixture = {"package": "packages/fixture/cmd/fixture", "stamp": "main.version", "plugins": [], "image": False, "floating": False}
        with tempfile.TemporaryDirectory() as scratch:
            repo = Path(scratch)
            (repo / ".github").mkdir()
            (repo / ".github/legion-cli.json").write_text(json.dumps({"binaries": {"fixture": fixture}, "targets": targets}))
            (repo / "packages/fixture/cmd/fixture").mkdir(parents=True)
            (repo / "packages/fixture/go.mod").write_text("module example.com/fixture\n\ngo 1.22\n")
            (repo / "packages/fixture/cmd/fixture/main.go").write_text("package main\n\nfunc main() {}\n")
            (repo / "LICENSE").write_text("fixture licence\n")
            env = os.environ | ({"PATH": f"{Path(fake_go).parent}{os.pathsep}{os.environ['PATH']}"} if fake_go else {})
            build = subprocess.run([producer, "build", "--version", "", "--out", "out", "--no-notices", "--no-pack"],
                                   cwd=repo, env=env, capture_output=True, text=True)
            self.assertEqual(build.returncode, 0, build.stderr)
            built = [json.loads(manifest.read_text())["name"] for manifest in (repo / "out/npm").glob("*/package.json")]
        self.assertNotEqual(built, [], "the build made no platform package")
        self.assertCountEqual(FAMILIES["legion_cli"]["npm"], built)

    def test_cli_pull_requests_check_every_release_path(self):
        # GitHub starts the workflow for a pull request event of a listed type that changes a file an
        # on.pull_request.paths pattern matches. Each file that either legion_cli list covers, and each
        # source file of the release tool and of the CLI programs, is checked against the trigger as the
        # file it is, whatever way the lists spell its directory.
        patterns = pull_request_paths(self)
        lists = [FAMILIES["legion_cli"][key] for key in ("paths", "patch_paths")]
        release = sorted(path for path in tracked_paths() if any(covered(path, entries) for entries in lists))
        self.assertGreater(len(release), 0)
        built = go_sources("legion_cli_tool") | (go_sources("legion_cli") if (ROOT / "legion_cli_release_sources").exists() else set())
        self.assertGreater(len(built), 0)
        for paths in (release, sorted(built)):
            unmatched = [path for path in paths if not trigger_matches(patterns, path)]
            self.assertEqual(unmatched[:20], [], f"{len(unmatched)} files no pull_request.paths pattern matches")

    def test_no_exclude_cancels_a_path_its_list_names(self):
        # release-bump.sh hands each list to `git log --`, so git answers, over a scratch index, whether a
        # file that each named entry stands for survives the whole list, the exclusions included, in every
        # spelling git reads (exact, a wildcard, a parent directory, :! and :^, magic words): the named file
        # itself, or a file directly in a named directory (a tracked directory, or an entry ending in /).
        directories = tracked_directories()
        lists = {(family, key): entry.get(key, []) for family, entry in FAMILIES.items() if isinstance(entry, dict)
                 for key in ("paths", "patch_paths")}
        probes = {}
        for where, entries in lists.items():
            for path in entries:
                if not path.startswith(":"):
                    named = path.rstrip("/")
                    probe = f"{named}/release-paths-probe" if path.endswith("/") or named in directories else named
                    probes.setdefault(where, {})[probe] = path
        every = {probe for own in probes.values() for probe in own}
        for (where, entries), missed in zip(lists.items(), missed_by_git_each(every, list(lists.values()))):
            with self.subTest(family=where[0], key=where[1]):
                self.assertGreater(len(probes.get(where, {})), 0)
                self.assertEqual([probes[where][probe] for probe in missed if probe in probes[where]], [])

    def test_the_go_programs_are_the_ones_the_release_builds(self):
        for family, module, sources in (
            ("legion", "packages/daemon", ("scripts/release-build-legion.sh",)),
            ("legion_envoy", "packages/envoy", ("scripts/release-build-agent-secrets.sh", "workflows/release.yaml")),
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
        for family in ("pi_envoy", "pi_legion", "claude_envoy"):
            with self.subTest(family=family):
                packages = plugin_packages(family)
                self.assertIn("packages/pi-shared", packages)
                for key in ("paths", "patch_paths"):
                    self.assertEqual([entry for entry in FAMILIES[family][key] if entry.startswith(":")], [])
                self.assertEqual(sorted(package for package in packages if not covered(package + "/", FAMILIES[family]["paths"])), [])

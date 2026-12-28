"""Read change bases that do not load with the pinned Bazel, and name the packages a change touches.

No other test holds the two facts of Bazel that bazel_patterns.fail_to_load rests on: its exit
status for a package that does not load, and the build event for a repository it could not fetch.
"""

import contextlib
import os
import re
import subprocess
import tempfile
import unittest
from pathlib import Path

import size_ratchet
from bazel_patterns import touched_packages

DEFS = '''def _pass(ctx):
    pass

fixture_test = rule(implementation = _pass, test = True)
'''
MODULE = '''module(name = "fixture")
bazel_dep(name = "platforms", version = "{platforms}")
single_version_override(module_name = "platforms", version = "{platforms}")
http_archive = use_repo_rule("@bazel_tools//tools/build_defs/repo:http.bzl", "http_archive")
http_archive(name = "gone", sha256 = "{digest}", url = "http://127.0.0.1:9/gone.tar.gz")
'''
LOADS_DEFS = 'load("//:defs.bzl", "fixture_test")\n'
HEALTHY = LOADS_DEFS + 'fixture_test(name = "steady_test")\n'


def git(*args):
    identity = ("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid")
    return subprocess.check_output(["git", *identity, *args], text=True).strip()


def write(files):
    for path, content in files.items():
        Path(path).parent.mkdir(parents=True, exist_ok=True)
        Path(path).write_text(content)


def commit(files):
    write(files)
    git("add", "-A")
    git("commit", "-q", "-m", "fixture")
    return git("rev-parse", "HEAD")


class RepositoryTest(unittest.TestCase):
    def setUp(self):
        self.work = Path(self.enterContext(tempfile.TemporaryDirectory())).resolve()
        repository = self.work / "repository"
        repository.mkdir()
        self.enterContext(contextlib.chdir(repository))
        git("init", "-q")


class BaseGraphTest(RepositoryTest):
    @classmethod
    def setUpClass(cls):
        """A registry of the modules that Bazel itself depends on, so that no query downloads one."""
        cls.registry = Path(cls.enterClassContext(tempfile.TemporaryDirectory()))
        (cls.registry / "MODULE.bazel").touch()
        install = subprocess.check_output(
            [os.environ.get("BAZEL", "bazel"), "--batch", "info", "install_base"], cwd=cls.registry, text=True).strip()
        own = Path(install, "embedded_tools/MODULE.bazel").read_text()
        cls.modules = dict(re.findall(r'^bazel_dep\(name = "([^"]+)", version = "([^"]+)"', own, re.M))
        for name, version in cls.modules.items():
            module = cls.registry / "modules" / name / version
            module.mkdir(parents=True)
            (module / "MODULE.bazel").write_text(f'module(name = "{name}", version = "{version}")\n')
            (module / "source.json").write_text(
                f'{{"url": "http://127.0.0.1:9/{name}.tar.gz", "integrity": "sha256-{"A" * 43}="}}')

    def base_with(self, broken):
        return commit({
            ".bazelrc": f"common --registry=file://{self.registry} --lockfile_mode=off "
                        "--incompatible_autoload_externally= --repository_disable_download\n",
            "MODULE.bazel": MODULE.format(platforms=self.modules["platforms"], digest="0" * 64),
            "BUILD.bazel": "",
            "defs.bzl": DEFS,
            "healthy/BUILD.bazel": HEALTHY,
            "broken/BUILD.bazel": broken,
        })

    def test_a_repeated_argument_leaves_the_rest_of_the_base_readable(self):
        base = self.base_with(
            LOADS_DEFS + 'fixture_test(\n    name = "twice_test",\n    tags = ["a"],\n    tags = ["b"],\n)\n')
        commit({
            "broken/BUILD.bazel": LOADS_DEFS + 'fixture_test(name = "twice_test", tags = ["a"])\n',
            "healthy/BUILD.bazel": HEALTHY + 'fixture_test(name = "new_test")\n',
        })
        graph = size_ratchet.base_graph(base, self.work)
        self.assertEqual(graph.tests(), ["//healthy:steady_test"])
        self.assertEqual(graph.unloaded, {"//broken"})

    def test_a_repository_that_was_not_fetched_leaves_the_base_unread(self):
        base = self.base_with('load("@gone//:defs.bzl", "gone")\n')
        commit({"broken/BUILD.bazel": ""})
        with self.assertRaisesRegex(ValueError, f"cannot read the rule graph at change base {base}: .*gone"):
            size_ratchet.base_graph(base, self.work)

    def test_an_unrelated_broken_package_leaves_the_base_unread(self):
        duplicate = LOADS_DEFS + 'fixture_test(name = "twice_test", tags = ["a"], tags = ["b"])\n'
        self.base_with(duplicate)
        base = commit({"unrelated/BUILD.bazel": duplicate})
        commit({"broken/BUILD.bazel": LOADS_DEFS + 'fixture_test(name = "twice_test", tags = ["a"])\n'})
        with self.assertRaisesRegex(ValueError, f"cannot read the rule graph at change base {base}: .*unrelated"):
            size_ratchet.base_graph(base, self.work)


class TouchedPackagesTest(RepositoryTest):
    def test_names_each_package_whose_loading_reads_a_changed_path(self):
        commit({
            "BUILD.bazel": "",
            "defs/BUILD.bazel": "",
            "defs/inner.bzl": "",
            "defs/outer.bzl": 'load(":inner.bzl", "inner")\n',
            "near/BUILD.bazel": 'load(\n    "//defs:outer.bzl",\n    "outer",\n)\n',
            "near/below/BUILD.bazel": "",
            "canonical/BUILD.bazel": "load('@@//defs:inner.bzl', 'inner')\n",
            "elsewhere/BUILD.bazel": 'load("@other//defs:inner.bzl", "inner")\n',
            "elsewhere/data/file.txt": "",
        })
        for case, changes, packages in (
            ("a BUILD file", {"near/BUILD.bazel": "M"}, ["near"]),
            ("the root's BUILD file", {"BUILD.bazel": "M"}, ["."]),
            ("a .bzl file, through another", {"defs/inner.bzl": "M"}, ["canonical", "near"]),
            ("a .bzl file the base lacks", {"defs/gone.bzl": "A"}, ["defs"]),
            ("what a file holds", {"elsewhere/data/file.txt": "M"}, []),
            ("a file that a glob can match", {"elsewhere/data/new.txt": "A"}, ["elsewhere"]),
            ("a package that ends its parent's globs", {"near/below/BUILD.bazel": "D"}, ["near", "near/below"]),
            ("a package the base lacks", {"elsewhere/data/BUILD.bazel": "A"}, ["elsewhere"]),
        ):
            with self.subTest(case=case):
                self.assertEqual([str(package) for package in touched_packages(changes)], packages)


if __name__ == "__main__":
    unittest.main()
